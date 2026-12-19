// Package gateway implements the Master side of the Minion control protocol:
// mTLS authentication, certificate purpose enforcement, connection epochs,
// heartbeats and session takeover.
package gateway

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"

	"dux/internal/domain/workflow"
	"dux/internal/proto/minion/v1"
	"dux/internal/store"
)

// Protocol constants.
const (
	ProtocolMajor          uint32 = 1
	ProtocolMinor          uint32 = 0
	DefaultHeartbeat              = 30 * time.Second
	DefaultOfflineTimeout         = 90 * time.Second
	DefaultGatewayID              = "gateway-1"
	RejectProtocolIncompat        = "PROTOCOL_INCOMPATIBLE"
	RejectInvalidHandshake        = "INVALID_HANDSHAKE"
	RejectHostUnknown             = "HOST_UNKNOWN"
	RejectIdentityMismatch        = "IDENTITY_MISMATCH"
	RejectCertUnregistered        = "CERT_UNREGISTERED"
	RejectCertRevoked             = "CERT_REVOKED"
	RejectCertExpired             = "CERT_EXPIRED"
	RejectCertNotYetValid         = "CERT_NOT_YET_VALID"
	RejectNoClientCert            = "NO_CLIENT_CERTIFICATE"
	RejectHostDisabled            = "HOST_DISABLED"
	RejectHostNotApproved         = "HOST_NOT_APPROVED"
	RejectStaleSession            = "STALE_SESSION"
	RejectDatabaseUnavail         = "DATABASE_UNAVAILABLE"
	RejectInternal                = "INTERNAL"
)

// DBProvider resolves a healthy metadata database handle.
type DBProvider interface {
	Driver() store.Driver
	Resolve(ctx context.Context) (*sql.DB, error)
}

// Config configures the gateway session manager.
type Config struct {
	GatewayID            string
	HeartbeatInterval    time.Duration
	OfflineTimeout       time.Duration
	DispatchPollInterval time.Duration
	JobLeaseDuration     time.Duration
	JobDeadline          time.Duration
	Clock                func() time.Time
	Logger               *slog.Logger
}

type activeSession struct {
	hostID string
	epoch  int64
	done   chan struct{}
	once   sync.Once

	mu    sync.Mutex
	code  string
	retry bool
}

func (a *activeSession) terminate(code string, retryable bool) {
	a.mu.Lock()
	if a.code == "" {
		a.code = code
		a.retry = retryable
	}
	a.mu.Unlock()
	a.once.Do(func() { close(a.done) })
}

func (a *activeSession) termination() (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.code == "" {
		return RejectStaleSession, true
	}
	return a.code, a.retry
}

// dispatchStore is the narrow store surface used for gateway dispatch. It has
// no global sweep operation: stale-session sweeping belongs to the process
// lifecycle, while dispatch uses local per-host session/lease checks.
type dispatchStore interface {
	CheckDispatchSession(ctx context.Context, q store.DBTX, driver store.Driver, owner, hostID string, epoch int64, offlineTimeout time.Duration, now time.Time) error
	ClaimJobsForSession(ctx context.Context, db *sql.DB, driver store.Driver, owner, hostID string, epoch int64, offlineTimeout time.Duration, limit int, now time.Time, lease time.Duration) ([]store.Job, error)
	DispatchRunDeadline(ctx context.Context, q store.DBTX, driver store.Driver, owner, hostID string, epoch int64, jobID string, leaseEpoch int64, offlineTimeout time.Duration, now time.Time) (*time.Time, error)
}

type sqlDispatchStore struct{}

func (sqlDispatchStore) CheckDispatchSession(ctx context.Context, q store.DBTX, driver store.Driver, owner, hostID string, epoch int64, offlineTimeout time.Duration, now time.Time) error {
	return store.CheckDispatchSession(ctx, q, driver, owner, hostID, epoch, offlineTimeout, now)
}

func (sqlDispatchStore) ClaimJobsForSession(ctx context.Context, db *sql.DB, driver store.Driver, owner, hostID string, epoch int64, offlineTimeout time.Duration, limit int, now time.Time, lease time.Duration) ([]store.Job, error) {
	return store.ClaimJobsForSession(ctx, db, driver, owner, hostID, epoch, offlineTimeout, limit, now, lease)
}

func (sqlDispatchStore) DispatchRunDeadline(ctx context.Context, q store.DBTX, driver store.Driver, owner, hostID string, epoch int64, jobID string, leaseEpoch int64, offlineTimeout time.Duration, now time.Time) (*time.Time, error) {
	return store.DispatchRunDeadline(ctx, q, driver, owner, hostID, epoch, jobID, leaseEpoch, offlineTimeout, now)
}

// Server implements the AgentService control stream.
type Server struct {
	minionv1.UnimplementedAgentServiceServer

	db       DBProvider
	cfg      Config
	dispatch dispatchStore

	mu       sync.Mutex
	sessions map[string]*activeSession
}

// NewServer builds a gateway control server.
func NewServer(db DBProvider, cfg Config) *Server {
	if cfg.GatewayID == "" {
		cfg.GatewayID = DefaultGatewayID
	}
	if cfg.HeartbeatInterval <= 0 {
		cfg.HeartbeatInterval = DefaultHeartbeat
	}
	if cfg.OfflineTimeout <= 0 {
		cfg.OfflineTimeout = DefaultOfflineTimeout
	}
	if cfg.DispatchPollInterval <= 0 {
		cfg.DispatchPollInterval = 200 * time.Millisecond
	}
	if cfg.JobLeaseDuration <= 0 {
		cfg.JobLeaseDuration = 60 * time.Second
	}
	if cfg.JobDeadline <= 0 {
		cfg.JobDeadline = 5 * time.Minute
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Server{db: db, cfg: cfg, dispatch: sqlDispatchStore{}, sessions: map[string]*activeSession{}}
}

// Register registers the service on a gRPC server.
func (s *Server) Register(gs *grpc.Server) {
	minionv1.RegisterAgentServiceServer(gs, s)
}

// HeartbeatInterval returns the advertised heartbeat period.
func (s *Server) HeartbeatInterval() time.Duration { return s.cfg.HeartbeatInterval }

// OfflineTimeout returns the stale-session cutoff duration.
func (s *Server) OfflineTimeout() time.Duration { return s.cfg.OfflineTimeout }

func (s *Server) now() time.Time {
	return s.cfg.Clock().UTC().Truncate(time.Microsecond)
}

// DisconnectHost terminates any active stream for hostID (used when a host is
// disabled).  A later reconnect is rejected by the host status check.
func (s *Server) DisconnectHost(hostID string) {
	s.mu.Lock()
	active := s.sessions[hostID]
	s.mu.Unlock()
	if active != nil {
		active.terminate(RejectHostDisabled, false)
	}
}

func (s *Server) register(active *activeSession) *activeSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.sessions[active.hostID]
	s.sessions[active.hostID] = active
	return prev
}

func (s *Server) unregister(active *activeSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur := s.sessions[active.hostID]; cur == active {
		delete(s.sessions, active.hostID)
	}
}

// ActiveEpoch reports the currently active stream epoch for a host, if any.
func (s *Server) ActiveEpoch(hostID string) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	active := s.sessions[hostID]
	if active == nil {
		return 0, false
	}
	return active.epoch, true
}

// SweepStale marks sessions without a heartbeat for the offline timeout as
// unknown. It returns the number of sessions updated.
func (s *Server) SweepStale(ctx context.Context) (int64, error) {
	db, err := s.db.Resolve(ctx)
	if err != nil {
		return 0, err
	}
	now := s.now()
	cutoff := now.Add(-s.cfg.OfflineTimeout)
	return store.MarkStaleSessions(ctx, db, s.db.Driver(), cutoff, now)
}

type recvResult struct {
	frame *minionv1.AgentFrame
	err   error
}

func sendReject(stream grpc.BidiStreamingServer[minionv1.AgentFrame, minionv1.MasterFrame], code, reason string, retryable bool) {
	_ = stream.Send(&minionv1.MasterFrame{
		Frame: &minionv1.MasterFrame_Reject{
			Reject: &minionv1.Reject{Code: code, Reason: reason, Retryable: retryable},
		},
	})
}

func sendWelcome(stream grpc.BidiStreamingServer[minionv1.AgentFrame, minionv1.MasterFrame], w *minionv1.Welcome) error {
	return stream.Send(&minionv1.MasterFrame{Frame: &minionv1.MasterFrame_Welcome{Welcome: w}})
}

func peerCertificate(ctx context.Context) (*x509.Certificate, error) {
	p, ok := peer.FromContext(ctx)
	if !ok || p.AuthInfo == nil {
		return nil, errors.New("no peer credentials")
	}
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return nil, errors.New("peer did not use TLS")
	}
	if len(tlsInfo.State.PeerCertificates) == 0 {
		return nil, errors.New("no client certificate")
	}
	return tlsInfo.State.PeerCertificates[0], nil
}

// Fingerprint returns the lowercase SHA-256 hex digest of a DER certificate.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

// HostIDFromCertificate extracts the bound host ID from a URI SAN of the form
// spiffe://dux/host/<host-id>. It returns "" when no such SAN is present.
func HostIDFromCertificate(cert *x509.Certificate) string {
	for _, u := range cert.URIs {
		if strings.EqualFold(u.Scheme, "spiffe") && strings.EqualFold(u.Host, "dux") && strings.HasPrefix(u.Path, "/host/") {
			return strings.TrimPrefix(u.Path, "/host/")
		}
	}
	return ""
}

// OpenControl implements the bidirectional control stream.
func (s *Server) OpenControl(stream grpc.BidiStreamingServer[minionv1.AgentFrame, minionv1.MasterFrame]) error {
	stop := make(chan struct{})
	defer close(stop)
	recvCh := make(chan recvResult, 4)
	go func() {
		defer close(recvCh)
		for {
			frame, err := stream.Recv()
			select {
			case recvCh <- recvResult{frame: frame, err: err}:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	var first recvResult
	select {
	case rr, ok := <-recvCh:
		if !ok {
			return nil
		}
		first = rr
	case <-stream.Context().Done():
		return nil
	}
	if first.err != nil {
		if errors.Is(first.err, io.EOF) {
			return nil
		}
		return nil
	}
	hello := first.frame.GetHello()
	if hello == nil {
		sendReject(stream, RejectInvalidHandshake, "first frame must be Hello", false)
		return nil
	}
	if hello.ProtocolMajor != ProtocolMajor {
		sendReject(stream, RejectProtocolIncompat, "unsupported protocol major version", false)
		return nil
	}
	if strings.TrimSpace(hello.HostId) == "" {
		sendReject(stream, RejectInvalidHandshake, "host_id is required", false)
		return nil
	}
	leaf, err := peerCertificate(stream.Context())
	if err != nil {
		sendReject(stream, RejectNoClientCert, "client certificate required", false)
		return nil
	}
	sanHostID := HostIDFromCertificate(leaf)
	if sanHostID == "" || sanHostID != hello.HostId {
		sendReject(stream, RejectIdentityMismatch, "certificate identity does not match host_id", false)
		return nil
	}
	fingerprint := Fingerprint(leaf)

	ctx, cancel := context.WithTimeout(stream.Context(), 10*time.Second)
	defer cancel()
	db, err := s.db.Resolve(ctx)
	if err != nil {
		sendReject(stream, RejectDatabaseUnavail, "metadata database is unavailable", true)
		return nil
	}
	driver := s.db.Driver()
	now := s.now()
	host, err := store.GetHostByID(ctx, db, driver, hello.HostId)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			sendReject(stream, RejectHostUnknown, "host is not registered", false)
			return nil
		}
		sendReject(stream, RejectDatabaseUnavail, "metadata database is unavailable", true)
		return nil
	}
	cert, err := store.GetCertificateByFingerprint(ctx, db, driver, fingerprint)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			sendReject(stream, RejectCertUnregistered, "certificate fingerprint is not registered", false)
			return nil
		}
		sendReject(stream, RejectDatabaseUnavail, "metadata database is unavailable", true)
		return nil
	}
	if cert.HostID != host.ID {
		// Same IP or reused certificate cannot overwrite another host's identity.
		sendReject(stream, RejectIdentityMismatch, "certificate is registered to another host", false)
		return nil
	}
	if cert.RevokedAt != nil {
		sendReject(stream, RejectCertRevoked, "certificate has been revoked", false)
		return nil
	}
	if now.Before(cert.NotBefore) {
		sendReject(stream, RejectCertNotYetValid, "certificate is not yet valid", false)
		return nil
	}
	if !now.Before(cert.NotAfter) {
		sendReject(stream, RejectCertExpired, "certificate has expired", false)
		return nil
	}
	if host.Status == store.HostStatusDisabled {
		sendReject(stream, RejectHostDisabled, "host is disabled", false)
		return nil
	}
	// Registration certificates may only observe approval status and never
	// create a runtime session or receive tasks.
	if cert.Purpose == store.CertPurposeRegister {
		if err := sendWelcome(stream, &minionv1.Welcome{
			HostId:                   host.ID,
			Approved:                 false,
			HostStatus:               host.Status,
			SessionEpoch:             0,
			HeartbeatIntervalSeconds: uint32(s.cfg.HeartbeatInterval / time.Second),
			ServerTime:               timestamp(now),
			OfflineTimeoutSeconds:    uint32(s.cfg.OfflineTimeout / time.Second),
		}); err != nil {
			return nil
		}
		s.awaitObserverClose(stream, recvCh)
		return nil
	}
	if cert.Purpose != store.CertPurposeRuntime {
		sendReject(stream, RejectCertUnregistered, "certificate purpose is not valid for control", false)
		return nil
	}
	if host.Status != store.HostStatusApproved {
		if err := sendWelcome(stream, &minionv1.Welcome{
			HostId:                   host.ID,
			Approved:                 false,
			HostStatus:               host.Status,
			SessionEpoch:             0,
			HeartbeatIntervalSeconds: uint32(s.cfg.HeartbeatInterval / time.Second),
			ServerTime:               timestamp(now),
			OfflineTimeoutSeconds:    uint32(s.cfg.OfflineTimeout / time.Second),
		}); err != nil {
			return nil
		}
		s.awaitObserverClose(stream, recvCh)
		return nil
	}

	// Approved runtime connection: atomically bump the session epoch, keep
	// only the new certificate active and record agent metadata.
	session, err := s.connectRuntime(ctx, db, driver, host.ID, fingerprint, hello, now)
	if err != nil {
		sendReject(stream, RejectDatabaseUnavail, "failed to establish session", true)
		return nil
	}
	active := &activeSession{hostID: host.ID, epoch: session.Epoch, done: make(chan struct{})}
	prev := s.register(active)
	if prev != nil {
		prev.terminate(RejectStaleSession, true)
	}
	defer s.unregister(active)

	if err := sendWelcome(stream, &minionv1.Welcome{
		HostId:                   host.ID,
		Approved:                 true,
		HostStatus:               host.Status,
		SessionEpoch:             uint64(session.Epoch),
		HeartbeatIntervalSeconds: uint32(s.cfg.HeartbeatInterval / time.Second),
		ServerTime:               timestamp(now),
		OfflineTimeoutSeconds:    uint32(s.cfg.OfflineTimeout / time.Second),
	}); err != nil {
		return nil
	}
	// Acknowledge unconfirmed receipts carried in Hello: already-committed
	// results get a duplicate ack; unknown ones stay unacknowledged so the
	// minion resends them.
	for _, receipt := range hello.GetUnackedReceipts() {
		if receipt == nil {
			continue
		}
		s.ackPendingReceipt(stream, db, driver, host.ID, receipt)
	}

	ticker := time.NewTicker(s.cfg.DispatchPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-active.done:
			code, retry := active.termination()
			sendReject(stream, code, "session terminated", retry)
			return nil
		case <-stream.Context().Done():
			return nil
		case <-ticker.C:
			if !s.pumpDispatch(stream, db, driver, host.ID, session.Epoch) {
				return nil
			}
		case rr, ok := <-recvCh:
			if !ok {
				return nil
			}
			if rr.err != nil {
				return nil
			}
			frame := rr.frame
			if frame == nil {
				continue
			}
			switch payload := frame.Frame.(type) {
			case *minionv1.AgentFrame_Hello:
				sendReject(stream, RejectInvalidHandshake, "duplicate Hello frame", false)
				return nil
			case *minionv1.AgentFrame_Heartbeat:
				if payload.Heartbeat == nil {
					continue
				}
				if uint64(session.Epoch) != payload.Heartbeat.SessionEpoch {
					sendReject(stream, RejectStaleSession, "session epoch is no longer current", true)
					return nil
				}
				if !s.handleHeartbeat(stream, db, driver, host.ID, session.Epoch) {
					return nil
				}
			case *minionv1.AgentFrame_Accepted:
				if payload.Accepted == nil {
					continue
				}
				ctx, cancel := context.WithTimeout(stream.Context(), 5*time.Second)
				_, err := store.UpdateJobProgress(ctx, db, driver, host.ID, session.Epoch, payload.Accepted.JobId, payload.Accepted.Attempt, workflow.EventJobAccept, s.now())
				cancel()
				if err != nil {
					if errors.Is(err, store.ErrStaleSession) {
						sendReject(stream, RejectStaleSession, "session epoch is no longer current", true)
						return nil
					}
					s.cfg.Logger.Warn("persist accepted frame failed", "host_id", host.ID)
				}
			case *minionv1.AgentFrame_Progress:
				if payload.Progress == nil {
					continue
				}
				ctx, cancel := context.WithTimeout(stream.Context(), 5*time.Second)
				_, err := store.UpdateJobProgress(ctx, db, driver, host.ID, session.Epoch, payload.Progress.JobId, payload.Progress.Attempt, workflow.EventJobProgress, s.now())
				cancel()
				if err != nil {
					if errors.Is(err, store.ErrStaleSession) {
						sendReject(stream, RejectStaleSession, "session epoch is no longer current", true)
						return nil
					}
					s.cfg.Logger.Warn("persist progress frame failed", "host_id", host.ID)
				}
			case *minionv1.AgentFrame_Result:
				if payload.Result == nil {
					continue
				}
				if !s.handleResult(stream, db, driver, host.ID, session.Epoch, payload.Result) {
					return nil
				}
			}
		}
	}
}

func (s *Server) pumpDispatch(stream grpc.BidiStreamingServer[minionv1.AgentFrame, minionv1.MasterFrame], db *sql.DB, driver store.Driver, hostID string, epoch int64) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := s.now()
	// Local per-host check only: never run a global stale-session UPDATE from
	// every connection poll. Background sweeper (App.Serve) owns global
	// sweeping; claim and send checks enforce heartbeat freshness locally.
	if err := s.dispatch.CheckDispatchSession(ctx, db, driver, s.cfg.GatewayID, hostID, epoch, s.cfg.OfflineTimeout, now); err != nil {
		if !errors.Is(err, store.ErrDispatchSession) {
			s.cfg.Logger.Warn("check session before dispatch failed", "host_id", hostID)
		}
		// Keep the stream open so results/heartbeats still flow; a superseded
		// or disabled session is rejected by the heartbeat/takeover path.
		return true
	}
	jobs, err := s.dispatch.ClaimJobsForSession(ctx, db, driver, s.cfg.GatewayID, hostID, epoch, s.cfg.OfflineTimeout, 8, now, s.cfg.JobLeaseDuration)
	if err != nil {
		s.cfg.Logger.Warn("claim jobs failed", "host_id", hostID)
		return true
	}
	for i := range jobs {
		job := jobs[i]
		// Fresh clock per send: later sends in the same batch must not cross
		// heartbeat timeout or lease expiry boundaries.
		sendNow := s.now()
		runDeadline, err := s.dispatch.DispatchRunDeadline(ctx, db, driver, s.cfg.GatewayID, hostID, epoch, job.ID, job.LeaseEpoch, s.cfg.OfflineTimeout, sendNow)
		if errors.Is(err, store.ErrDispatchRun) {
			continue
		}
		if err != nil {
			if errors.Is(err, store.ErrDispatchSession) || errors.Is(err, store.ErrDispatchLease) {
				// Abnormally stop dispatch for this stream without touching
				// result/ack paths; old results remain commitable and can be
				// replayed on reconnect with their receipts.
				s.cfg.Logger.Warn("dispatch aborted at boundary", "host_id", hostID, "job_id", job.ID)
				return false
			}
			s.cfg.Logger.Warn("dispatch boundary check failed", "host_id", hostID)
			return true
		}
		deadline := sendNow.Add(s.cfg.JobDeadline)
		if runDeadline != nil {
			if !s.now().Before(*runDeadline) {
				continue
			}
			if runDeadline.Before(deadline) {
				deadline = *runDeadline
			}
		}
		frame := &minionv1.MasterFrame{Frame: &minionv1.MasterFrame_Dispatch{Dispatch: &minionv1.Dispatch{
			JobId:          job.ID,
			Attempt:        uint32(job.Attempt),
			Action:         job.ActionKey,
			ParamsDigest:   job.ParamsDigest,
			TypedParams:    []byte(job.ParamsJSON),
			Deadline:       timestamp(deadline),
			ResourceFence:  uint64(job.LeaseEpoch),
			BindingVersion: 0,
		}}}
		if err := stream.Send(frame); err != nil {
			return false
		}
	}
	return true
}

func (s *Server) handleResult(stream grpc.BidiStreamingServer[minionv1.AgentFrame, minionv1.MasterFrame], db *sql.DB, driver store.Driver, hostID string, epoch int64, r *minionv1.Result) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	outcome := ""
	switch r.Outcome {
	case minionv1.JobOutcome_JOB_OUTCOME_SUCCEEDED:
		outcome = string(workflow.JobSucceeded)
	case minionv1.JobOutcome_JOB_OUTCOME_FAILED:
		outcome = string(workflow.JobFailed)
	case minionv1.JobOutcome_JOB_OUTCOME_UNKNOWN:
		outcome = string(workflow.JobUnknown)
	}
	ack, err := store.CommitJobResult(ctx, db, driver, hostID, epoch, store.JobResult{
		JobID:          r.JobId,
		Attempt:        r.Attempt,
		ParamsDigest:   r.ParamsDigest,
		ResultID:       r.ResultId,
		Outcome:        outcome,
		ErrorCode:      r.ErrorCode,
		EvidenceDigest: r.EvidenceDigest,
		Payload:        r.ResultPayload,
	}, s.now())
	if err != nil {
		// Do not acknowledge a result that was not committed.
		s.cfg.Logger.Warn("commit job result failed", "host_id", hostID, "job_id", r.JobId)
		return false
	}
	if ack.ResultID == "" {
		ack.ResultID = r.ResultId
	}
	frame := &minionv1.MasterFrame{Frame: &minionv1.MasterFrame_ResultAck{ResultAck: &minionv1.ResultAck{
		ResultId:     ack.ResultID,
		Committed:    ack.Committed,
		Duplicate:    ack.Duplicate,
		ConflictCode: ack.ConflictCode,
	}}}
	if err := stream.Send(frame); err != nil {
		return false
	}
	return true
}

// ackPendingReceipt answers a Hello unacked receipt: duplicate if already
// committed for this host, otherwise not committed so the minion resends.
func (s *Server) ackPendingReceipt(stream grpc.BidiStreamingServer[minionv1.AgentFrame, minionv1.MasterFrame], db *sql.DB, driver store.Driver, hostID string, receipt *minionv1.PendingReceipt) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ack := &minionv1.ResultAck{ResultId: receipt.ResultId}
	job, err := store.GetJob(ctx, db, driver, receipt.JobId)
	if err != nil {
		ack.ConflictCode = "NOT_COMMITTED"
	} else if job.TargetID != hostID {
		ack.ConflictCode = "TARGET_MISMATCH"
	} else if workflow.JobState(job.State).Terminal() && job.ResultID == receipt.ResultId {
		ack.Committed = true
		ack.Duplicate = true
	} else {
		ack.ConflictCode = "NOT_COMMITTED"
	}
	_ = stream.Send(&minionv1.MasterFrame{Frame: &minionv1.MasterFrame_ResultAck{ResultAck: ack}})
}

func (s *Server) connectRuntime(ctx context.Context, db *sql.DB, driver store.Driver, hostID, fingerprint string, hello *minionv1.Hello, now time.Time) (*store.MinionSession, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := store.UpdateHostAgentInfo(ctx, tx, driver, hostID, hello.AgentVersion, int(hello.ProtocolMajor), int(hello.ProtocolMinor), hello.Capabilities, now); err != nil {
		return nil, err
	}
	session, err := store.ConnectSession(ctx, tx, driver, hostID, fingerprint, s.cfg.GatewayID, now)
	if err != nil {
		return nil, err
	}
	// New runtime certificate takes over: revoke older runtime certificates.
	if err := store.RevokeOtherRuntimeCertificates(ctx, tx, driver, hostID, fingerprint, "system:rotation", now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return session, nil
}

// handleHeartbeat refreshes the session if the epoch is current and the host
// remains approved. It returns false when the stream must terminate.
func (s *Server) handleHeartbeat(stream grpc.BidiStreamingServer[minionv1.AgentFrame, minionv1.MasterFrame], db *sql.DB, driver store.Driver, hostID string, epoch int64) bool {
	ctx, cancel := context.WithTimeout(stream.Context(), 10*time.Second)
	defer cancel()
	now := s.now()
	ok, err := store.HeartbeatSession(ctx, db, driver, hostID, epoch, now)
	if err != nil {
		sendReject(stream, RejectDatabaseUnavail, "metadata database is unavailable", true)
		return false
	}
	if ok {
		return true
	}
	// Distinguish disabled/revoked hosts from a superseded epoch.
	if host, err := store.GetHostByID(ctx, db, driver, hostID); err == nil && host.Status == store.HostStatusDisabled {
		sendReject(stream, RejectHostDisabled, "host is disabled", false)
		return false
	}
	sendReject(stream, RejectStaleSession, "session epoch is no longer current", true)
	return false
}

// awaitObserverClose keeps a non-runtime (registration/unapproved) stream open
// while ignoring task frames; it never creates a runtime session.
func (s *Server) awaitObserverClose(stream grpc.BidiStreamingServer[minionv1.AgentFrame, minionv1.MasterFrame], recvCh <-chan recvResult) {
	for {
		select {
		case <-stream.Context().Done():
			return
		case rr, ok := <-recvCh:
			if !ok || rr.err != nil {
				return
			}
		}
	}
}

// ServeGRPC starts a gRPC server with the supplied TLS config on ln.
func (s *Server) ServeGRPC(ln net.Listener, tlsConfig *tls.Config) (*grpc.Server, error) {
	opts := []grpc.ServerOption{}
	if tlsConfig != nil {
		opts = append(opts, grpc.Creds(credentials.NewTLS(tlsConfig)))
	}
	gs := grpc.NewServer(opts...)
	s.Register(gs)
	go func() {
		_ = gs.Serve(ln)
	}()
	return gs, nil
}
