// Package minion implements the host-side agent: protocol client, local
// journal, read-only discovery and metrics collection. It never holds platform
// metadata database credentials.
package minion

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"dux/internal/proto/minion/v1"
)

// Protocol version advertised by this minion.
const (
	ProtocolMajor uint32 = 1
	ProtocolMinor uint32 = 0

	DefaultHeartbeatInterval = 30 * time.Second
	DefaultMinBackoff        = time.Second
	DefaultMaxBackoff        = 60 * time.Second
)

// Config configures the minion control-stream client.
type Config struct {
	HostID       string
	BootID       string
	AgentVersion string
	GatewayAddr  string
	Capabilities []string

	// TLSConfig is required for mTLS. Use internal/mtls.ClientConfig to load
	// key/cert/CA files.
	TLSConfig *tls.Config

	// HeartbeatInterval overrides the server-advertised interval when > 0.
	HeartbeatInterval time.Duration
	MinBackoff        time.Duration
	MaxBackoff        time.Duration
	Clock             func() time.Time
	Logger            *slog.Logger
	Jitter            func() float64
	DialOptions       []grpc.DialOption
	// Executor, when set, processes Dispatch frames using the local journal.
	Executor *Executor
	// ExtraPendingReceipts are included in Hello in addition to journal
	// receipts.
	ExtraPendingReceipts []*minionv1.PendingReceipt
}

// RejectError represents a server-side Reject frame.
type RejectError struct {
	Code      string
	Reason    string
	Retryable bool
}

func (e *RejectError) Error() string {
	return fmt.Sprintf("minion rejected: %s: %s", e.Code, e.Reason)
}

// IsReject reports whether err is a server Reject and extracts it.
func IsReject(err error) (*RejectError, bool) {
	var re *RejectError
	if errors.As(err, &re) {
		return re, true
	}
	return nil, false
}

var errNotApproved = errors.New("minion: host is not approved")

// Client maintains a minion control session with reconnect/backoff.
type Client struct {
	cfg    Config
	rng    *rand.Rand
	randMu sync.Mutex
}

// NewClient validates configuration and builds a client.
func NewClient(cfg Config) (*Client, error) {
	cfg.HostID = strings.TrimSpace(cfg.HostID)
	cfg.GatewayAddr = strings.TrimSpace(cfg.GatewayAddr)
	if cfg.HostID == "" {
		return nil, errors.New("minion: host_id is required")
	}
	if cfg.GatewayAddr == "" {
		return nil, errors.New("minion: gateway_addr is required")
	}
	if cfg.BootID == "" {
		cfg.BootID = fmt.Sprintf("boot-%d", time.Now().UnixNano())
	}
	if cfg.AgentVersion == "" {
		cfg.AgentVersion = "0.1.0-dev"
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = DefaultMinBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = DefaultMaxBackoff
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.Jitter == nil {
		cfg.Jitter = rand.Float64
	}
	return &Client{cfg: cfg, rng: rand.New(rand.NewSource(time.Now().UnixNano()))}, nil
}

// BackoffDelay computes the full-jitter exponential backoff for an attempt
// (0-based) within [0, min(maxBackoff, minBackoff*2^attempt)].
func BackoffDelay(attempt int, minBackoff, maxBackoff time.Duration, jitter float64) time.Duration {
	if minBackoff <= 0 {
		minBackoff = DefaultMinBackoff
	}
	if maxBackoff < minBackoff {
		maxBackoff = minBackoff
	}
	if attempt < 0 {
		attempt = 0
	}
	capDelay := minBackoff
	for i := 0; i < attempt; i++ {
		if capDelay >= maxBackoff {
			capDelay = maxBackoff
			break
		}
		capDelay *= 2
		if capDelay > maxBackoff || capDelay <= 0 {
			capDelay = maxBackoff
			break
		}
	}
	if capDelay > maxBackoff {
		capDelay = maxBackoff
	}
	if jitter < 0 {
		jitter = 0
	}
	if jitter > 1 {
		jitter = 1
	}
	return time.Duration(float64(capDelay) * jitter)
}

func (c *Client) jitter() float64 {
	c.randMu.Lock()
	defer c.randMu.Unlock()
	if c.rng == nil {
		return 0.5
	}
	return c.rng.Float64()
}

func (c *Client) tlsConfig() (*tls.Config, error) {
	if c.cfg.TLSConfig != nil {
		return c.cfg.TLSConfig, nil
	}
	return nil, errors.New("minion: TLSConfig (mTLS) is required")
}

// Session is an open control stream.
type Session struct {
	hostID            string
	stream            grpc.BidiStreamingClient[minionv1.AgentFrame, minionv1.MasterFrame]
	conn              *grpc.ClientConn
	Welcome           *minionv1.Welcome
	HeartbeatInterval time.Duration
	seq               atomic.Uint64
}

// Open dials the gateway, sends Hello and waits for Welcome or Reject.
func (c *Client) Open(ctx context.Context) (*Session, error) {
	tlsCfg, err := c.tlsConfig()
	if err != nil {
		return nil, err
	}
	opts := append([]grpc.DialOption{}, c.cfg.DialOptions...)
	if len(opts) == 0 {
		opts = append(opts, grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)))
	}
	conn, err := grpc.NewClient(c.cfg.GatewayAddr, opts...)
	if err != nil {
		return nil, fmt.Errorf("minion: dial gateway: %w", err)
	}
	stream, err := minionv1.NewAgentServiceClient(conn).OpenControl(ctx)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("minion: open control stream: %w", err)
	}
	hello := &minionv1.Hello{
		HostId:        c.cfg.HostID,
		BootId:        c.cfg.BootID,
		AgentVersion:  c.cfg.AgentVersion,
		ProtocolMajor: ProtocolMajor,
		ProtocolMinor: ProtocolMinor,
		Capabilities:  append([]string(nil), c.cfg.Capabilities...),
	}
	if c.cfg.Executor != nil && c.cfg.Executor.Journal() != nil {
		if pending, err := c.cfg.Executor.Journal().Pending(ctx); err == nil {
			for _, rec := range pending {
				hello.UnackedReceipts = append(hello.UnackedReceipts, &minionv1.PendingReceipt{
					ResultId: rec.ResultID,
					JobId:    rec.JobID,
					Attempt:  rec.Attempt,
				})
			}
		}
	}
	hello.UnackedReceipts = append(hello.UnackedReceipts, c.cfg.ExtraPendingReceipts...)
	if err := stream.Send(&minionv1.AgentFrame{Frame: &minionv1.AgentFrame_Hello{Hello: hello}}); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("minion: send hello: %w", err)
	}
	frame, err := stream.Recv()
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("minion: await welcome: %w", err)
	}
	if rej := frame.GetReject(); rej != nil {
		_ = conn.Close()
		return nil, &RejectError{Code: rej.Code, Reason: rej.Reason, Retryable: rej.Retryable}
	}
	welcome := frame.GetWelcome()
	if welcome == nil {
		_ = conn.Close()
		return nil, errors.New("minion: expected Welcome or Reject frame")
	}
	interval := time.Duration(welcome.HeartbeatIntervalSeconds) * time.Second
	if interval <= 0 {
		interval = DefaultHeartbeatInterval
	}
	if c.cfg.HeartbeatInterval > 0 {
		interval = c.cfg.HeartbeatInterval
	}
	return &Session{
		hostID:            c.cfg.HostID,
		stream:            stream,
		conn:              conn,
		Welcome:           welcome,
		HeartbeatInterval: interval,
	}, nil
}

// Approved reports whether the server accepted a runtime session.
func (s *Session) Approved() bool { return s.Welcome != nil && s.Welcome.Approved }

// Epoch returns the session epoch granted by the gateway.
func (s *Session) Epoch() uint64 {
	if s.Welcome == nil {
		return 0
	}
	return s.Welcome.SessionEpoch
}

// SendHeartbeat sends one heartbeat on the stream.
func (s *Session) SendHeartbeat(ctx context.Context) error {
	seq := s.seq.Add(1)
	err := s.stream.Send(&minionv1.AgentFrame{Frame: &minionv1.AgentFrame_Heartbeat{Heartbeat: &minionv1.Heartbeat{
		SessionEpoch: s.Epoch(),
		Seq:          seq,
	}}})
	if err != nil {
		return fmt.Errorf("minion: send heartbeat: %w", err)
	}
	return nil
}

// Recv reads the next MasterFrame.
func (s *Session) Recv() (*minionv1.MasterFrame, error) {
	return s.stream.Recv()
}

// Close closes the underlying connection.
func (s *Session) Close() error {
	if s.conn != nil {
		return s.conn.Close()
	}
	return nil
}

// Recipient-safe send helpers -------------------------------------------------

func (s *Session) send(frame *minionv1.AgentFrame) error {
	if err := s.stream.Send(frame); err != nil {
		return err
	}
	return nil
}

// SendAccepted sends an Accepted frame after the job intent was journaled.
func (s *Session) SendAccepted(jobID string, attempt uint32, digest string) error {
	return s.send(&minionv1.AgentFrame{Frame: &minionv1.AgentFrame_Accepted{Accepted: &minionv1.Accepted{
		JobId: jobID, Attempt: attempt, Seq: 1, Stage: "accepted", Digest: digest,
	}}})
}

// SendProgress sends a Progress frame.
func (s *Session) SendProgress(jobID string, attempt uint32, seq uint64, stage, digest string) error {
	return s.send(&minionv1.AgentFrame{Frame: &minionv1.AgentFrame_Progress{Progress: &minionv1.Progress{
		JobId: jobID, Attempt: attempt, Seq: seq, Stage: stage, Digest: digest,
	}}})
}

// SendResult sends a terminal Result frame.
func (s *Session) SendResult(res ExecutionResult) error {
	outcome := minionv1.JobOutcome_JOB_OUTCOME_UNSPECIFIED
	switch res.Outcome {
	case OutcomeSucceeded:
		outcome = minionv1.JobOutcome_JOB_OUTCOME_SUCCEEDED
	case OutcomeFailed:
		outcome = minionv1.JobOutcome_JOB_OUTCOME_FAILED
	case OutcomeUnknown:
		outcome = minionv1.JobOutcome_JOB_OUTCOME_UNKNOWN
	}
	return s.send(&minionv1.AgentFrame{Frame: &minionv1.AgentFrame_Result{Result: &minionv1.Result{
		JobId:          res.JobID,
		Attempt:        res.Attempt,
		ParamsDigest:   res.ParamsDigest,
		ResultId:       res.ResultID,
		Outcome:        outcome,
		ErrorCode:      res.ErrorCode,
		EvidenceDigest: res.EvidenceDigest,
		ResultPayload:  res.Payload,
	}}})
}

// Serve reads frames, sends heartbeats and executes Dispatch frames through
// executor. ResultAck clears the journal payload; unacked results remain for
// reconnect replay.
func (s *Session) Serve(ctx context.Context, executor *Executor) error {
	if s.Welcome == nil || !s.Welcome.Approved {
		<-ctx.Done()
		return ctx.Err()
	}
	type recvMsg struct {
		frame *minionv1.MasterFrame
		err   error
	}
	recvCh := make(chan recvMsg, 4)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		defer close(recvCh)
		for {
			frame, err := s.Recv()
			select {
			case recvCh <- recvMsg{frame: frame, err: err}:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(s.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := s.SendHeartbeat(ctx); err != nil {
				return err
			}
		case msg, ok := <-recvCh:
			if !ok {
				return errors.New("minion: control stream closed")
			}
			if msg.err != nil {
				return msg.err
			}
			frame := msg.frame
			if rej := frame.GetReject(); rej != nil {
				return &RejectError{Code: rej.Code, Reason: rej.Reason, Retryable: rej.Retryable}
			}
			if ack := frame.GetResultAck(); ack != nil {
				if err := s.handleResultAck(ctx, executor, ack); err != nil {
					return err
				}
				continue
			}
			if d := frame.GetDispatch(); d != nil {
				if executor == nil {
					continue
				}
				if err := s.handleDispatch(ctx, executor, d); err != nil {
					return err
				}
			}
		}
	}
}

func (s *Session) handleResultAck(ctx context.Context, executor *Executor, ack *minionv1.ResultAck) error {
	if executor == nil || executor.Journal() == nil || ack == nil {
		return nil
	}
	if ack.Committed || ack.Duplicate {
		_, err := executor.Journal().Ack(ctx, ack.ResultId, time.Now().UTC())
		return err
	}
	// A NOT_COMMITTED response to a Hello receipt means the prior result frame
	// was lost (e.g. the dispatch stream was closed at a boundary). Re-send the
	// journaled result with the same result_id until the gateway acknowledges
	// it; the journal keeps the pending receipt across reconnects.
	if ack.ConflictCode == "NOT_COMMITTED" && ack.ResultId != "" {
		pending, err := executor.Journal().Pending(ctx)
		if err != nil {
			return err
		}
		for _, rec := range pending {
			if rec.Acked || rec.ResultID != ack.ResultId {
				continue
			}
			outcome := rec.Outcome
			if outcome == "" {
				outcome = OutcomeUnknown
			}
			return s.SendResult(ExecutionResult{
				JobID:          rec.JobID,
				Attempt:        rec.Attempt,
				ParamsDigest:   rec.ParamsDigest,
				ResultID:       rec.ResultID,
				Outcome:        outcome,
				ErrorCode:      rec.ErrorCode,
				EvidenceDigest: rec.EvidenceDigest,
				Payload:        rec.Payload,
			})
		}
	}
	return nil
}

func (s *Session) handleDispatch(ctx context.Context, executor *Executor, d *minionv1.Dispatch) error {
	dispatch := Dispatch{
		JobID:          d.JobId,
		Attempt:        d.Attempt,
		Action:         d.Action,
		ParamsDigest:   d.ParamsDigest,
		TypedParams:    d.TypedParams,
		ResourceFence:  d.ResourceFence,
		BindingVersion: d.BindingVersion,
	}
	if d.Deadline != nil && d.Deadline.AsTime().Year() > 1 {
		dispatch.Deadline = d.Deadline.AsTime()
	}
	res, duplicate, err := executor.Handle(ctx, dispatch)
	if err != nil {
		// Journal failures are reported as failed results without executing
		// (except a write that already ran, where the journal keeps unknown
		// state for manual review).
		if errors.Is(err, ErrDiskFull) || errors.Is(err, ErrDigestMismatch) || errors.Is(err, ErrJournalUnavailable) {
			if res.Outcome == "" {
				res.Outcome = OutcomeFailed
			}
			if res.ErrorCode == "" {
				res.ErrorCode = "JOURNAL_UNAVAILABLE"
			}
			if res.ResultID == "" {
				res.ResultID = fmt.Sprintf("local-%d", time.Now().UnixNano())
			}
			if res.ParamsDigest == "" {
				res.ParamsDigest = dispatch.ParamsDigest
			}
			return s.SendResult(res)
		}
		return err
	}
	if !duplicate {
		if err := s.SendAccepted(res.JobID, res.Attempt, res.ParamsDigest); err != nil {
			return err
		}
	}
	return s.SendResult(res)
}

// Run reads server frames and sends heartbeats until the stream fails or ctx
// is cancelled. A Reject frame is returned as *RejectError.
func (s *Session) Run(ctx context.Context) error {
	if s.Welcome == nil || !s.Welcome.Approved {
		<-ctx.Done()
		return ctx.Err()
	}
	type recvMsg struct {
		frame *minionv1.MasterFrame
		err   error
	}
	recvCh := make(chan recvMsg, 4)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		defer close(recvCh)
		for {
			frame, err := s.Recv()
			select {
			case recvCh <- recvMsg{frame: frame, err: err}:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(s.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := s.SendHeartbeat(ctx); err != nil {
				return err
			}
		case msg, ok := <-recvCh:
			if !ok {
				return errors.New("minion: control stream closed")
			}
			if msg.err != nil {
				return msg.err
			}
			if rej := msg.frame.GetReject(); rej != nil {
				return &RejectError{Code: rej.Code, Reason: rej.Reason, Retryable: rej.Retryable}
			}
		}
	}
}

// Run maintains a control connection until ctx is cancelled, reconnecting with
// exponential backoff and full jitter. Non-retryable rejects stop the loop.
func (c *Client) Run(ctx context.Context) error {
	attempt := 0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		sess, err := c.Open(ctx)
		if err == nil {
			if !sess.Approved() {
				c.cfg.Logger.Info("minion registration observed",
					"host_id", c.cfg.HostID,
					"status", sess.Welcome.GetHostStatus(),
					"approved", false,
				)
				err = errNotApproved
			} else {
				c.cfg.Logger.Info("minion connected",
					"host_id", c.cfg.HostID,
					"epoch", sess.Epoch(),
					"gateway", c.cfg.GatewayAddr,
				)
				if c.cfg.Executor != nil {
					err = sess.Serve(ctx, c.cfg.Executor)
				} else {
					err = sess.Run(ctx)
				}
			}
			_ = sess.Close()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if rej, ok := IsReject(err); ok && !rej.Retryable {
			return rej
		}
		delay := BackoffDelay(attempt, c.cfg.MinBackoff, c.cfg.MaxBackoff, c.jitter())
		attempt++
		if delay <= 0 {
			delay = time.Millisecond
		}
		c.cfg.Logger.Warn("minion connection lost; reconnecting",
			"host_id", c.cfg.HostID,
			"retry_in_ms", delay.Milliseconds(),
			"reason", sanitizeReason(err),
		)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func sanitizeReason(err error) string {
	if err == nil {
		return ""
	}
	if rej, ok := IsReject(err); ok {
		return rej.Code
	}
	if errors.Is(err, errNotApproved) {
		return "HOST_NOT_APPROVED"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "CANCELLED"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "TIMEOUT"
	}
	return "CONNECTION_ERROR"
}
