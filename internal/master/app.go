package master

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"google.golang.org/grpc"

	"dux/internal/config"
	"dux/internal/domain/access"
	"dux/internal/master/controller"
	"dux/internal/master/gateway"
	"dux/internal/master/worker"
	"dux/internal/store"
)

// AppOptions configures a master process.
type AppOptions struct {
	Config  config.Config
	Version string
	Logger  *slog.Logger
	// Guard protects /system/status and authenticated routes. A nil guard
	// wires the real session/policy middleware from AuthService.
	Guard Guard
	// Optional overrides used by tests.
	Policy         *access.Policy
	Clock          func() time.Time
	PasswordHasher access.PasswordHasher
}

// App is a running master role (all, api, controller, worker or gateway).
// Every role shares the same status endpoints; API routes are added as the
// corresponding capabilities are implemented.
type App struct {
	cfg           config.Config
	version       string
	logger        *slog.Logger
	guard         Guard
	manager       *store.Manager
	status        *StatusService
	auth          *AuthService
	gateway       *gateway.Server
	hosts         *HostService
	runs          *RunService
	discovery     *DiscoveryService
	candidates    *CandidateService
	clusters      *ClusterService
	reconciler    *controller.Reconciler
	worker        *worker.Worker
	gatewayServer *grpc.Server
	gatewayListen net.Listener
	router        *http.Server
	engine        http.Handler
}

// NewApp validates wiring and builds the HTTP handler without opening the
// database yet (so readiness can report 503 while the metadata DB is down).
func NewApp(opts AppOptions) (*App, error) {
	if err := opts.Config.Validate(); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	storeCfg, err := opts.Config.Database.StoreConfig()
	if err != nil {
		return nil, err
	}
	manager := store.NewManager(storeCfg)
	features := NormalizeFeatures(map[string]bool{
		"discovery":    opts.Config.Features.Discovery,
		"monitoring":   opts.Config.Features.Monitoring,
		"deployment":   opts.Config.Features.Deployment,
		"operations":   opts.Config.Features.Operations,
		"data":         opts.Config.Features.Data,
		"automation":   opts.Config.Features.Automation,
		"self_service": opts.Config.Features.SelfService,
	})
	status := NewStatusService(opts.Config.Server.Role, version, manager, features)

	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}
	idle := time.Duration(opts.Config.Auth.SessionIdleMinutes) * time.Minute
	maxTTL := time.Duration(opts.Config.Auth.SessionMaxHours) * time.Hour
	auth := NewAuthService(manager, AuthOptions{
		DiscoveryEnabled:   opts.Config.Features.Discovery,
		Policy:             opts.Policy,
		Clock:              clock,
		Hasher:             opts.PasswordHasher,
		SessionIdleTimeout: idle,
		SessionMaxTTL:      maxTTL,
		CookieSecure:       opts.Config.Auth.CookieSecure,
		Logger:             logger,
	})
	heartbeat := time.Duration(opts.Config.Gateway.HeartbeatIntervalSeconds) * time.Second
	if heartbeat <= 0 {
		heartbeat = gateway.DefaultHeartbeat
	}
	offline := time.Duration(opts.Config.Gateway.OfflineTimeoutSeconds) * time.Second
	if offline <= 0 {
		offline = gateway.DefaultOfflineTimeout
	}
	gwServer := gateway.NewServer(manager, gateway.Config{
		GatewayID:         opts.Config.Gateway.ID,
		HeartbeatInterval: heartbeat,
		OfflineTimeout:    offline,
		Clock:             clock,
		Logger:            logger,
	})
	hosts := NewHostService(manager, auth, gwServer, clock, offline, logger)
	runs := NewRunService(manager, auth, clock, logger)
	discovery := NewDiscoveryService(manager, auth, runs, clock, logger)
	reconciler := controller.NewReconciler(manager)
	discovery.OnObservations = reconciler.ApplyObservations
	candidates := NewCandidateService(manager, auth, clock)
	clusters := NewClusterService(manager, auth, clock, logger)
	workerLease := time.Duration(opts.Config.Worker.LeaseSeconds) * time.Second
	if workerLease <= 0 {
		workerLease = 30 * time.Second
	}
	workerPoll := time.Duration(opts.Config.Worker.PollIntervalMilliseconds) * time.Millisecond
	if workerPoll <= 0 {
		workerPoll = 250 * time.Millisecond
	}
	workerRetry := time.Duration(opts.Config.Worker.RetryDelayMilliseconds) * time.Millisecond
	if workerRetry <= 0 {
		workerRetry = 250 * time.Millisecond
	}
	workerOwner := opts.Config.Worker.Owner
	if workerOwner == "" {
		workerOwner = "worker-1"
	}
	w := worker.New(manager, worker.Config{
		Owner:        workerOwner,
		Lease:        workerLease,
		PollInterval: workerPoll,
		RetryDelay:   workerRetry,
		Clock:        clock,
		Logger:       logger,
		FinalizeRuns: discovery.FinalizeRuns,
	})
	guard := opts.Guard
	if guard == nil {
		guard = func(action string) gin.HandlerFunc { return auth.Require(action) }
	}
	router := NewRouter()
	status.RegisterStatusRoutes(router, guard)
	registerAuthRoutes(router, auth)
	hosts.RegisterRoutes(router)
	runs.RegisterRoutes(router)
	discovery.RegisterRoutes(router)
	candidates.RegisterRoutes(router)
	clusters.RegisterRoutes(router)

	app := &App{
		cfg:        opts.Config,
		version:    version,
		logger:     logger,
		guard:      guard,
		manager:    manager,
		status:     status,
		auth:       auth,
		gateway:    gwServer,
		hosts:      hosts,
		runs:       runs,
		discovery:  discovery,
		candidates: candidates,
		clusters:   clusters,
		reconciler: reconciler,
		worker:     w,
		engine:     router,
	}
	app.router = &http.Server{
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return app, nil
}

func registerAuthRoutes(router *gin.Engine, auth *AuthService) {
	router.POST("/api/v1/sessions", auth.Login)
	router.GET("/api/v1/me", auth.RequireSession("session.read"), auth.Me)
	router.POST("/api/v1/me/password", auth.RequireSession(auditActionPasswordChange), auth.ChangePassword)
	router.DELETE("/api/v1/sessions/current", auth.RequireSession("session.delete"), auth.Logout)
	router.GET("/api/v1/roles", auth.Require(access.ActionRolesRead), auth.ListRoles)
	router.PUT("/api/v1/roles/:id", auth.Require(access.ActionRolesManage), auth.UpdateRole)
	router.GET("/api/v1/audit-events", auth.Require(access.ActionAuditRead), auth.ListAuditEvents)
}

// runStaleSweeper periodically marks sessions without a fresh heartbeat as
// unknown until ctx is cancelled.
func (a *App) runStaleSweeper(ctx context.Context) {
	sweep := func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := a.gateway.SweepStale(sctx); err != nil && !errors.Is(err, context.Canceled) {
			a.logger.Debug("background stale session sweep failed")
		}
	}
	sweep()
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep()
		}
	}
}

// SweepStaleOnce marks sessions stale using the app clock. It is exposed for
// operations tooling and tests; Serve runs the same sweep in the background.
func (a *App) SweepStaleOnce(ctx context.Context) (int64, error) {
	return a.gateway.SweepStale(ctx)
}

// Handler returns the HTTP handler for tests.
func (a *App) Handler() http.Handler { return a.engine }

// Status exposes the status service (used by tests and future middleware).
func (a *App) Status() *StatusService { return a.status }

// Manager exposes the lazy metadata database manager.
func (a *App) Manager() *store.Manager { return a.manager }

// Auth exposes the authentication service.
func (a *App) Auth() *AuthService { return a.auth }

// Gateway exposes the gateway session manager.
func (a *App) Gateway() *gateway.Server { return a.gateway }

// HostService exposes the host service.
func (a *App) HostService() *HostService { return a.hosts }

// Runs exposes the run service.
func (a *App) Runs() *RunService { return a.runs }

// Discovery exposes the discovery service.
func (a *App) Discovery() *DiscoveryService { return a.discovery }

// Candidates exposes the candidate service.
func (a *App) Candidates() *CandidateService { return a.candidates }

// Clusters exposes the cluster service.
func (a *App) Clusters() *ClusterService { return a.clusters }

// Reconciler exposes the identity reconciler.
func (a *App) Reconciler() *controller.Reconciler { return a.reconciler }

// Worker exposes the workflow worker for tests.
func (a *App) Worker() *worker.Worker { return a.worker }

// Run listens on the configured address and serves until ctx is cancelled or
// the listener fails. It performs a graceful shutdown and closes the database
// pool before returning.
func (a *App) Run(ctx context.Context) error {
	addr := a.cfg.Server.Listen
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	return a.Serve(ctx, ln)
}

// Serve runs the HTTP server on ln until ctx is cancelled. The listener is
// closed before Serve returns.
func (a *App) Serve(ctx context.Context, ln net.Listener) error {
	defer a.manager.Close()
	defer func() { _ = ln.Close() }()

	role := a.cfg.Server.Role
	workerCtx, workerCancel := context.WithCancel(ctx)
	defer workerCancel()
	workerDone := make(chan struct{})
	workerStarted := false
	if role == config.RoleAll || role == config.RoleWorker {
		workerStarted = true
		go func() {
			defer close(workerDone)
			_ = a.worker.Run(workerCtx)
		}()
	}
	defer func() {
		workerCancel()
		if workerStarted {
			<-workerDone
		}
	}()
	// Background stale-session sweep is part of the process lifecycle so
	// offline detection never depends on an API query. Gateway dispatch also
	// re-checks eligibility/freshness before claiming or sending jobs.
	sweeperStarted := false
	sweeperDone := make(chan struct{})
	sweeperCtx, sweeperCancel := context.WithCancel(ctx)
	if role == config.RoleAll || role == config.RoleController || role == config.RoleGateway || role == config.RoleAPI {
		sweeperStarted = true
		go func() {
			defer close(sweeperDone)
			a.runStaleSweeper(sweeperCtx)
		}()
	}
	defer func() {
		sweeperCancel()
		if sweeperStarted {
			<-sweeperDone
		}
	}()
	if (role == config.RoleAll || role == config.RoleGateway) && a.cfg.Gateway.Listen != "" {
		tlsCfg, err := gateway.ServerTLSConfig(a.cfg.Gateway.CertFile, a.cfg.Gateway.KeyFile, a.cfg.Gateway.ClientCAFile)
		if err != nil {
			return err
		}
		gwLn, err := net.Listen("tcp", a.cfg.Gateway.Listen)
		if err != nil {
			return fmt.Errorf("listen gateway %s: %w", a.cfg.Gateway.Listen, err)
		}
		gs, err := a.gateway.ServeGRPC(gwLn, tlsCfg)
		if err != nil {
			_ = gwLn.Close()
			return err
		}
		a.gatewayServer = gs
		a.gatewayListen = gwLn
		defer func() {
			gs.Stop()
			_ = gwLn.Close()
		}()
		a.logger.Info("gateway mTLS listener started", "id", a.cfg.Gateway.ID, "listen", gwLn.Addr().String())
	}

	a.logger.Info("master started",
		"role", a.cfg.Server.Role,
		"roles", a.status.ActiveRoles,
		"listen", ln.Addr().String(),
		"version", a.version,
		"database_driver", a.status.DB.Driver(),
	)
	// Give operators dual-database bootstrap guidance without exposing DSNs.
	a.logger.Info("metadata database bootstrap: use `master migrate --config <file>` after writing a mysql 8.0+ or postgres 14+ DSN to a restricted file referenced by database.dsn_file")

	if ln.Addr() != nil && a.router.Addr == "" {
		a.router.Addr = ln.Addr().String()
	}
	serveErr := make(chan error, 1)
	go func() {
		err := a.router.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		serveErr <- err
	}()

	select {
	case <-ctx.Done():
		timeout := time.Duration(a.cfg.Server.ShutdownTimeout) * time.Second
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		if err := a.router.Shutdown(shutdownCtx); err != nil {
			_ = a.router.Close()
			a.logger.Error("master shutdown failed", "role", a.cfg.Server.Role, "error", err.Error())
			return fmt.Errorf("shutdown: %w", err)
		}
		if err := <-serveErr; err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		a.logger.Info("master stopped", "role", a.cfg.Server.Role)
		return nil
	case err := <-serveErr:
		if err != nil {
			return fmt.Errorf("serve: %w", err)
		}
		return nil
	}
}
