package master

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"dux/internal/domain/access"
	"dux/internal/store"
)

const (
	// DefaultSessionIdleTimeout matches the 30 minute idle limit in the
	// security design.
	DefaultSessionIdleTimeout = 30 * time.Minute
	// DefaultSessionMaxTTL matches the 8 hour maximum session lifetime.
	DefaultSessionMaxTTL      = 8 * time.Hour
	defaultCookieName         = "dux_session"
	csrfHeader                = "X-CSRF-Token"
	maxJSONBodyBytes          = 1 << 20
	csrfKey                   = "dux-csrf-v1"
	auditActionSessionNew     = "session.create"
	auditActionSessionEnd     = "session.delete"
	auditActionRoleUpdate     = "role.update"
	auditActionAuditRead      = "audit.read"
	auditActionPasswordChange = "account.password.change"
	contextSubjectKey         = "dux.subject"
	contextSessionAuthKey     = "dux.session_auth"
	contextSessionTokenKey    = "dux.session_token"
	contextDBKey              = "dux.db"
)

// AuthOptions configures AuthService. Zero values pick secure defaults.
type AuthOptions struct {
	DiscoveryEnabled   bool
	Policy             *access.Policy
	Clock              func() time.Time
	Hasher             access.PasswordHasher
	SessionIdleTimeout time.Duration
	SessionMaxTTL      time.Duration
	CookieName         string
	CookieSecure       bool
	Logger             *slog.Logger
}

// AuthService implements login, sessions, CSRF protection, role management and
// audit querying.
type AuthService struct {
	discoveryEnabled   bool
	DB                 DBProvider
	Policy             *access.Policy
	Clock              func() time.Time
	Hasher             access.PasswordHasher
	SessionIdleTimeout time.Duration
	SessionMaxTTL      time.Duration
	CookieSecure       bool
	cookieNameValue    string
	logger             *slog.Logger
}

var (
	errAuthUnavailable     = errors.New("auth: database unavailable")
	errAuthUnauthenticated = errors.New("auth: unauthenticated")
)

// NewAuthService builds an AuthService with defaults for zero options.
func NewAuthService(db DBProvider, opts AuthOptions) *AuthService {
	policy := opts.Policy
	if policy == nil {
		policy = access.DefaultPolicy()
	}
	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}
	idle := opts.SessionIdleTimeout
	if idle <= 0 {
		idle = DefaultSessionIdleTimeout
	}
	maxTTL := opts.SessionMaxTTL
	if maxTTL <= 0 {
		maxTTL = DefaultSessionMaxTTL
	}
	name := opts.CookieName
	if name == "" {
		name = defaultCookieName
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &AuthService{
		discoveryEnabled:   opts.DiscoveryEnabled,
		DB:                 db,
		Policy:             policy,
		Clock:              clock,
		Hasher:             opts.Hasher,
		SessionIdleTimeout: idle,
		SessionMaxTTL:      maxTTL,
		CookieSecure:       opts.CookieSecure,
		cookieNameValue:    name,
		logger:             logger,
	}
}

func (s *AuthService) now() time.Time {
	return s.Clock().UTC().Truncate(time.Microsecond)
}

func (s *AuthService) cookieName() string {
	if s.cookieNameValue == "" {
		return defaultCookieName
	}
	return s.cookieNameValue
}

// DTOs ---------------------------------------------------------------------

// UserDTO is the redacted account identity returned by session endpoints.
type UserDTO struct {
	ID                 string `json:"id"`
	Username           string `json:"username"`
	Role               string `json:"role"`
	MustChangePassword bool   `json:"must_change_password"`
}

// GrantDTO is a redacted grant scope.
type GrantDTO struct {
	Action    string  `json:"action"`
	ProjectID string  `json:"project_id"`
	IDC       string  `json:"idc_id"`
	TargetID  string  `json:"target_id"`
	ExpiresAt *string `json:"expires_at"`
}

// SessionView is returned by POST /sessions and GET /me.
type SessionView struct {
	Features  SessionFeatures `json:"features"`
	User      UserDTO         `json:"user"`
	Actions   []string        `json:"actions"`
	Scopes    []GrantDTO      `json:"scopes"`
	CSRFToken string          `json:"csrf_token"`
	ExpiresAt string          `json:"expires_at"`
}

// RoleViewDTO is returned by GET /roles and PUT /roles/{id}.
type RoleViewDTO struct {
	ID              string     `json:"id"`
	AccountID       string     `json:"account_id"`
	Username        string     `json:"username"`
	Role            string     `json:"role"`
	AuthVersion     int64      `json:"auth_version"`
	AccountDisabled bool       `json:"account_disabled"`
	Grants          []GrantDTO `json:"grants"`
	CreatedAt       string     `json:"created_at"`
	UpdatedAt       string     `json:"updated_at"`
}

// AuditEventDTO is returned by GET /audit-events.
type AuditEventDTO struct {
	ID         string `json:"id"`
	RequestID  string `json:"request_id"`
	ActorID    string `json:"actor_id"`
	ActorName  string `json:"actor_name"`
	Action     string `json:"action"`
	TargetID   string `json:"target_id"`
	TargetType string `json:"target_type"`
	IDC        string `json:"idc_id"`
	ProjectID  string `json:"project_id"`
	Result     string `json:"result"`
	ReasonCode string `json:"reason_code"`
	OccurredAt string `json:"occurred_at"`
}

func buildSubject(account store.Account, role store.RoleBinding, grants []store.GrantScope) access.Subject {
	out := access.Subject{
		ID:          account.ID,
		Username:    account.Username,
		Role:        role.Name,
		AuthVersion: role.AuthVersion,
		Grants:      make([]access.Grant, 0, len(grants)),
	}
	for _, g := range grants {
		var expiresAt *time.Time
		if g.ExpiresAt != nil {
			t := g.ExpiresAt.UTC()
			expiresAt = &t
		}
		out.Grants = append(out.Grants, access.Grant{
			Action:    g.Action,
			ProjectID: g.ProjectID,
			IDC:       g.IDCID,
			TargetID:  g.TargetID,
			ExpiresAt: expiresAt,
		})
	}
	return out
}

func grantDTOs(grants []access.Grant) []GrantDTO {
	out := make([]GrantDTO, 0, len(grants))
	for _, g := range grants {
		dto := GrantDTO{Action: g.Action, ProjectID: g.ProjectID, IDC: g.IDC, TargetID: g.TargetID}
		if g.ExpiresAt != nil {
			t := g.ExpiresAt.UTC().Format(time.RFC3339)
			dto.ExpiresAt = &t
		}
		out = append(out, dto)
	}
	return out
}

func storeGrantDTOs(grants []store.GrantScope) []GrantDTO {
	out := make([]GrantDTO, 0, len(grants))
	for _, g := range grants {
		dto := GrantDTO{Action: g.Action, ProjectID: g.ProjectID, IDC: g.IDCID, TargetID: g.TargetID}
		if g.ExpiresAt != nil {
			t := g.ExpiresAt.UTC().Format(time.RFC3339)
			dto.ExpiresAt = &t
		}
		out = append(out, dto)
	}
	return out
}

func roleViewDTO(rv store.RoleView) RoleViewDTO {
	return RoleViewDTO{
		ID:              rv.ID,
		AccountID:       rv.AccountID,
		Username:        rv.Username,
		Role:            rv.Name,
		AuthVersion:     rv.AuthVersion,
		AccountDisabled: rv.AccountDisabled,
		Grants:          storeGrantDTOs(rv.Grants),
		CreatedAt:       rv.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:       rv.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// Token and CSRF helpers ---------------------------------------------------

func randomSessionToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func csrfTokenFor(sessionToken string) string {
	mac := hmac.New(sha256.New, []byte(csrfKey))
	mac.Write([]byte(sessionToken))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *AuthService) setSessionCookie(c *gin.Context, rawToken string, now, expiresAt time.Time) {
	maxAge := int(expiresAt.Sub(now).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     s.cookieName(),
		Value:    rawToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		Expires:  expiresAt,
		MaxAge:   maxAge,
	})
}

func (s *AuthService) clearSessionCookie(c *gin.Context) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     s.cookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.CookieSecure,
		SameSite: http.SameSiteLaxMode,
		Expires:  time.Unix(1, 0).UTC(),
		MaxAge:   -1,
	})
}

// Body decoding ------------------------------------------------------------

func decodeJSONBody(body io.Reader, dst any) error {
	if body == nil {
		return errors.New("request body is required")
	}
	dec := json.NewDecoder(io.LimitReader(body, maxJSONBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values are not allowed")
		}
		return err
	}
	return nil
}

// Audit helpers ------------------------------------------------------------

func (s *AuthService) writeAuditSeparate(c *gin.Context, db *sql.DB, actor *access.Subject, action, targetID, targetType, idc, projectID, result, reason string) {
	if db == nil {
		return
	}
	evt := &store.AuditEvent{
		RequestID:  RequestID(c),
		Action:     action,
		TargetID:   targetID,
		TargetType: targetType,
		IDC:        idc,
		ProjectID:  projectID,
		Result:     result,
		ReasonCode: reason,
		OccurredAt: s.now(),
	}
	if actor != nil {
		evt.ActorID = actor.ID
		evt.ActorName = actor.Username
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := store.InsertAuditEventSeparate(ctx, db, s.DB.Driver(), evt); err != nil {
		s.logger.Error("audit write failed", "action", action, "result", result)
	}
}

// Login handles POST /api/v1/sessions.
func (s *AuthService) Login(c *gin.Context) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSONBody(c.Request.Body, &req); err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid login request", nil, false)
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "username and password are required", nil, false)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	db, err := s.DB.Resolve(ctx)
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	driver := s.DB.Driver()
	norm := store.NormalizeUsername(username)
	account, err := store.GetAccountByUsername(ctx, db, driver, norm)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.writeAuditSeparate(c, db, &access.Subject{Username: truncate(norm, 128)}, auditActionSessionNew, "", "account", "", "", store.AuditDenied, "INVALID_CREDENTIALS")
			RespondError(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid username or password", nil, false)
			return
		}
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	ok, verifyErr := s.Hasher.Verify(account.PasswordHash, req.Password)
	if verifyErr != nil || !ok {
		s.writeAuditSeparate(c, db, &access.Subject{ID: account.ID, Username: account.Username}, auditActionSessionNew, account.ID, "account", "", "", store.AuditDenied, "INVALID_CREDENTIALS")
		RespondError(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid username or password", nil, false)
		return
	}
	if account.Disabled {
		s.writeAuditSeparate(c, db, &access.Subject{ID: account.ID, Username: account.Username}, auditActionSessionNew, account.ID, "account", "", "", store.AuditDenied, "ACCOUNT_DISABLED")
		RespondError(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid username or password", nil, false)
		return
	}
	role, err := store.GetRoleBindingByAccountID(ctx, db, driver, account.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.writeAuditSeparate(c, db, &access.Subject{ID: account.ID, Username: account.Username}, auditActionSessionNew, account.ID, "account", "", "", store.AuditDenied, "ROLE_MISSING")
			RespondError(c, http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid username or password", nil, false)
			return
		}
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if !access.IsKnownRole(role.Name) {
		s.writeAuditSeparate(c, db, &access.Subject{ID: account.ID, Username: account.Username}, auditActionSessionNew, account.ID, "account", "", "", store.AuditDenied, "ROLE_INVALID")
		RespondError(c, http.StatusForbidden, "FORBIDDEN", "account role is not configured", nil, false)
		return
	}
	grants, err := store.ListGrantsByAccount(ctx, db, driver, account.ID)
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	rawToken, err := randomSessionToken()
	if err != nil {
		RespondError(c, http.StatusInternalServerError, "INTERNAL", "failed to create session", nil, false)
		return
	}
	now := s.now()
	expiresAt := now.Add(s.SessionMaxTTL)
	idleExpires := now.Add(s.SessionIdleTimeout)
	if idleExpires.After(expiresAt) {
		idleExpires = expiresAt
	}
	sess := &store.Session{
		TokenHash:     hashSessionToken(rawToken),
		AccountID:     account.ID,
		RoleID:        role.ID,
		AuthVersion:   role.AuthVersion,
		CreatedAt:     now,
		LastSeenAt:    now,
		IdleExpiresAt: idleExpires,
		ExpiresAt:     expiresAt,
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := store.CreateSession(ctx, tx, driver, sess); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	evt := &store.AuditEvent{
		RequestID:  RequestID(c),
		ActorID:    account.ID,
		ActorName:  account.Username,
		Action:     auditActionSessionNew,
		TargetID:   account.ID,
		TargetType: "account",
		Result:     store.AuditSuccess,
		OccurredAt: now,
	}
	if err := store.InsertAuditEvent(ctx, tx, driver, evt); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if err := tx.Commit(); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	subject := buildSubject(*account, *role, grants)
	s.setSessionCookie(c, rawToken, now, expiresAt)
	s.respondSession(c, http.StatusOK, subject, account.Username, account.MustChangePassword, rawToken, expiresAt)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

type SessionFeatures struct {
	Discovery bool `json:"discovery"`
}

func (s *AuthService) requireDiscovery(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if s.discoveryEnabled {
			return
		}
		subject, _ := currentSubject(c)
		s.writeAuditSeparate(c, currentDB(c), &subject, action, "", "", "", "", store.AuditDenied, "FEATURE_DISABLED")
		AbortError(c, http.StatusForbidden, "FEATURE_DISABLED", "discovery is disabled", nil, false)
	}
}

func (s *AuthService) respondSession(c *gin.Context, status int, subject access.Subject, username string, mustChange bool, rawToken string, expiresAt time.Time) {
	now := s.now()
	actions := access.SubjectActionsAt(subject, now)
	if actions == nil {
		actions = []string{}
	}
	active := access.ActiveGrants(subject, now)
	RespondOK(c, status, SessionView{
		Features: SessionFeatures{Discovery: s.discoveryEnabled},
		User: UserDTO{
			ID:                 subject.ID,
			Username:           username,
			Role:               subject.Role,
			MustChangePassword: mustChange,
		},
		Actions:   actions,
		Scopes:    grantDTOs(active),
		CSRFToken: csrfTokenFor(rawToken),
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339),
	})
}

// Authentication middleware ------------------------------------------------

func (s *AuthService) authenticate(c *gin.Context) (*access.Subject, *store.SessionAuth, string, *sql.DB, error) {
	rawToken, err := c.Cookie(s.cookieName())
	if err != nil || rawToken == "" {
		return nil, nil, "", nil, errAuthUnauthenticated
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	db, err := s.DB.Resolve(ctx)
	if err != nil {
		return nil, nil, "", nil, errAuthUnavailable
	}
	driver := s.DB.Driver()
	sa, err := store.GetSessionAuth(ctx, db, driver, hashSessionToken(rawToken))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, "", db, errAuthUnauthenticated
		}
		return nil, nil, "", db, errAuthUnavailable
	}
	now := s.now()
	if sa.Session.RevokedAt != nil ||
		!now.Before(sa.Session.ExpiresAt) ||
		!now.Before(sa.Session.IdleExpiresAt) ||
		sa.Session.AuthVersion != sa.Role.AuthVersion ||
		sa.Account.Disabled ||
		!access.IsKnownRole(sa.Role.Name) {
		return nil, nil, "", db, errAuthUnauthenticated
	}
	grants, err := store.ListGrantsByAccount(ctx, db, driver, sa.Account.ID)
	if err != nil {
		return nil, nil, "", db, errAuthUnavailable
	}
	idleExpires := now.Add(s.SessionIdleTimeout)
	if idleExpires.After(sa.Session.ExpiresAt) {
		idleExpires = sa.Session.ExpiresAt
	}
	if err := store.TouchSession(ctx, db, driver, sa.Session.TokenHash, now, idleExpires); err != nil {
		// Session validity does not depend on the activity timestamp write;
		// log without exposing credentials.
		s.logger.Warn("session touch failed", "error", "database write failed")
	}
	subject := buildSubject(sa.Account, sa.Role, grants)
	return &subject, sa, rawToken, db, nil
}

func (s *AuthService) handleAuthFailure(c *gin.Context, action string, err error, db *sql.DB) {
	if errors.Is(err, errAuthUnavailable) {
		AbortError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if db == nil {
		db = s.bestEffortDB()
	}
	s.writeAuditSeparate(c, db, nil, action, "", "", "", "", store.AuditDenied, "UNAUTHENTICATED")
	AbortError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
}

func (s *AuthService) bestEffortDB() *sql.DB {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	db, err := s.DB.Resolve(ctx)
	if err != nil {
		return nil
	}
	return db
}

func (s *AuthService) csrfValid(c *gin.Context, rawToken string) bool {
	switch c.Request.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	got := c.GetHeader(csrfHeader)
	if got == "" {
		return false
	}
	want := csrfTokenFor(rawToken)
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func setAuthContext(c *gin.Context, subject access.Subject, sa *store.SessionAuth, rawToken string, db *sql.DB) {
	c.Set(contextSubjectKey, subject)
	if sa != nil {
		c.Set(contextSessionAuthKey, sa)
	}
	c.Set(contextSessionTokenKey, rawToken)
	if db != nil {
		c.Set(contextDBKey, db)
	}
}

// RequireSession authenticates the request and enforces CSRF on mutations
// without applying an action-level policy check (used by /me and logout).
func (s *AuthService) RequireSession(auditAction string) gin.HandlerFunc {
	return func(c *gin.Context) {
		subject, sa, rawToken, db, err := s.authenticate(c)
		if err != nil {
			s.handleAuthFailure(c, auditAction, err, db)
			return
		}
		if !s.csrfValid(c, rawToken) {
			s.writeAuditSeparate(c, db, subject, auditAction, "", "", "", "", store.AuditDenied, "CSRF_INVALID")
			AbortError(c, http.StatusForbidden, "CSRF_INVALID", "missing or invalid CSRF token", nil, false)
			return
		}
		setAuthContext(c, *subject, sa, rawToken, db)
		c.Next()
	}
}

// Require authenticates the request, checks the action against the policy and
// enforces CSRF on mutations.
func (s *AuthService) Require(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		subject, sa, rawToken, db, err := s.authenticate(c)
		if err != nil {
			s.handleAuthFailure(c, action, err, db)
			return
		}
		if err := s.Policy.Authorize(*subject, action, nil); err != nil {
			s.writeAuditSeparate(c, db, subject, action, "", "", "", "", store.AuditDenied, "FORBIDDEN")
			AbortError(c, http.StatusForbidden, "FORBIDDEN", "action not permitted", nil, false)
			return
		}
		// While a first-login password change is pending, only the session's
		// own identity query, password change and logout are permitted (those
		// routes use RequireSession, not Require).
		if sa != nil && sa.Account.MustChangePassword {
			s.writeAuditSeparate(c, db, subject, action, "", "", "", "", store.AuditDenied, "PASSWORD_CHANGE_REQUIRED")
			AbortError(c, http.StatusForbidden, "PASSWORD_CHANGE_REQUIRED", "password change required before using this action", map[string]string{"must_change_password": "true"}, false)
			return
		}
		if !s.csrfValid(c, rawToken) {
			s.writeAuditSeparate(c, db, subject, action, "", "", "", "", store.AuditDenied, "CSRF_INVALID")
			AbortError(c, http.StatusForbidden, "CSRF_INVALID", "missing or invalid CSRF token", nil, false)
			return
		}
		setAuthContext(c, *subject, sa, rawToken, db)
		c.Next()
	}
}

func currentSubject(c *gin.Context) (access.Subject, bool) {
	v, ok := c.Get(contextSubjectKey)
	if !ok {
		return access.Subject{}, false
	}
	s, ok := v.(access.Subject)
	return s, ok
}

func currentSessionAuth(c *gin.Context) (*store.SessionAuth, bool) {
	v, ok := c.Get(contextSessionAuthKey)
	if !ok {
		return nil, false
	}
	sa, ok := v.(*store.SessionAuth)
	return sa, ok
}

func currentSessionToken(c *gin.Context) string {
	v, _ := c.Get(contextSessionTokenKey)
	s, _ := v.(string)
	return s
}

func currentDB(c *gin.Context) *sql.DB {
	v, _ := c.Get(contextDBKey)
	db, _ := v.(*sql.DB)
	return db
}

// AuthorizeTargets checks per-target authorization for a handler. On denial it
// records a denial audit event in a separate transaction.
func (s *AuthService) AuthorizeTargets(c *gin.Context, action string, targets []access.Target) error {
	subject, ok := currentSubject(c)
	if !ok {
		AbortError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
		return access.ErrForbidden
	}
	err := s.Policy.Authorize(subject, action, targets)
	if err == nil {
		return nil
	}
	reason := "FORBIDDEN"
	if errors.Is(err, access.ErrOutOfScope) {
		reason = "OUT_OF_SCOPE"
	}
	var targetID, targetType, idc, projectID string
	if len(targets) > 0 {
		targetID = targets[0].ID
		targetType = targets[0].Kind
		idc = targets[0].IDC
		projectID = targets[0].ProjectID
	}
	s.writeAuditSeparate(c, currentDB(c), &subject, action, targetID, targetType, idc, projectID, store.AuditDenied, reason)
	return err
}

// RespondPolicyError writes the REST error for a policy denial. Single
// resource reads pass hideAsNotFound so out-of-scope objects are 404.
func (s *AuthService) RespondPolicyError(c *gin.Context, err error, hideAsNotFound bool) {
	if errors.Is(err, access.ErrOutOfScope) && hideAsNotFound {
		RespondError(c, http.StatusNotFound, "NOT_FOUND", "resource not found", nil, false)
		return
	}
	RespondError(c, http.StatusForbidden, "FORBIDDEN", "action not permitted for target", nil, false)
}

// Session handlers ---------------------------------------------------------

// Me handles GET /api/v1/me.
func (s *AuthService) Me(c *gin.Context) {
	subject, ok := currentSubject(c)
	if !ok {
		RespondError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
		return
	}
	sa, _ := currentSessionAuth(c)
	mustChange := false
	expiresAt := s.now().Add(s.SessionMaxTTL)
	if sa != nil {
		mustChange = sa.Account.MustChangePassword
		expiresAt = sa.Session.ExpiresAt
	}
	s.respondSession(c, http.StatusOK, subject, subject.Username, mustChange, currentSessionToken(c), expiresAt)
}

// Logout handles DELETE /api/v1/sessions/current.
func (s *AuthService) Logout(c *gin.Context) {
	subject, ok := currentSubject(c)
	if !ok {
		RespondError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
		return
	}
	token := currentSessionToken(c)
	db := currentDB(c)
	if db == nil {
		db = s.bestEffortDB()
		if db == nil {
			RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
			return
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	driver := s.DB.Driver()
	now := s.now()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := store.RevokeSession(ctx, tx, driver, hashSessionToken(token), now); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	evt := &store.AuditEvent{
		RequestID:  RequestID(c),
		ActorID:    subject.ID,
		ActorName:  subject.Username,
		Action:     auditActionSessionEnd,
		TargetID:   subject.ID,
		TargetType: "account",
		Result:     store.AuditSuccess,
		OccurredAt: now,
	}
	if err := store.InsertAuditEvent(ctx, tx, driver, evt); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if err := tx.Commit(); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	s.clearSessionCookie(c)
	RespondOK(c, http.StatusOK, gin.H{"revoked": true})
}

type passwordChangeRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// validateNewPassword enforces basic password-change rules without logging or
// echoing the supplied value.
func validateNewPassword(current, next string) string {
	if next == "" {
		return "new_password is required"
	}
	if len(next) < 8 {
		return "new_password must be at least 8 characters"
	}
	if len(next) > 1024 {
		return "new_password is too long"
	}
	if next == current {
		return "new_password must differ from current_password"
	}
	if strings.TrimSpace(next) == "" {
		return "new_password must not be blank"
	}
	return ""
}

// ChangePassword handles POST /api/v1/me/password. It verifies the current
// password, stores only the new Argon2id hash, clears the forced-change flag,
// revokes every session for the account and bumps the role auth version so a
// fresh login is required.
func (s *AuthService) ChangePassword(c *gin.Context) {
	subject, ok := currentSubject(c)
	if !ok {
		RespondError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
		return
	}
	sa, _ := currentSessionAuth(c)
	var req passwordChangeRequest
	if err := decodeJSONBody(c.Request.Body, &req); err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid password change request", map[string]string{"current_password": "required", "new_password": "required"}, false)
		return
	}
	if strings.TrimSpace(req.CurrentPassword) == "" {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "current_password is required", map[string]string{"current_password": "required"}, false)
		return
	}
	if reason := validateNewPassword(req.CurrentPassword, req.NewPassword); reason != "" {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", reason, map[string]string{"new_password": "invalid"}, false)
		return
	}
	db := currentDB(c)
	if db == nil {
		db = s.bestEffortDB()
		if db == nil {
			RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
			return
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	driver := s.DB.Driver()
	now := s.now()

	account, err := store.GetAccountByID(ctx, db, driver, subject.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
			return
		}
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if account.Disabled {
		RespondError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
		return
	}
	verified, verifyErr := s.Hasher.Verify(account.PasswordHash, req.CurrentPassword)
	if verifyErr != nil || !verified {
		s.writeAuditSeparate(c, db, &subject, auditActionPasswordChange, subject.ID, "account", "", "", store.AuditDenied, "INVALID_CURRENT_PASSWORD")
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_CURRENT_PASSWORD", "current password is incorrect", map[string]string{"current_password": "invalid"}, false)
		return
	}
	newHash, err := s.Hasher.Hash(req.NewPassword)
	if err != nil {
		RespondError(c, http.StatusInternalServerError, "INTERNAL", "failed to update password", nil, false)
		return
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	defer func() { _ = tx.Rollback() }()
	locked, err := store.GetAccountByIDForUpdate(ctx, tx, driver, subject.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
			return
		}
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if locked.PasswordHash != account.PasswordHash {
		// A concurrent credential change won; ask the caller to retry from a
		// fresh login instead of overwriting it.
		RespondError(c, http.StatusConflict, "VERSION_CONFLICT", "password was changed concurrently; sign in again", nil, false)
		return
	}
	if err := store.UpdateAccountPassword(ctx, tx, driver, locked.ID, newHash, false, now); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if err := store.RevokeSessionsByAccount(ctx, tx, driver, locked.ID, now); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	roleID := ""
	if sa != nil {
		roleID = sa.Role.ID
	}
	if roleID == "" {
		if rb, err := store.GetRoleBindingByAccountID(ctx, tx, driver, locked.ID); err == nil {
			roleID = rb.ID
		}
	}
	if roleID != "" {
		if _, err := store.BumpRoleAuthVersion(ctx, tx, driver, roleID, now); err != nil {
			RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
			return
		}
	}
	if err := store.InsertAuditEvent(ctx, tx, driver, &store.AuditEvent{
		RequestID:  RequestID(c),
		ActorID:    subject.ID,
		ActorName:  subject.Username,
		Action:     auditActionPasswordChange,
		TargetID:   locked.ID,
		TargetType: "account",
		Result:     store.AuditSuccess,
		OccurredAt: now,
	}); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if err := tx.Commit(); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	s.clearSessionCookie(c)
	RespondOK(c, http.StatusOK, gin.H{"changed": true, "relogin_required": true})
}

// Role handlers ------------------------------------------------------------

// ListRoles handles GET /api/v1/roles.
func (s *AuthService) ListRoles(c *gin.Context) {
	db := currentDB(c)
	if db == nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	views, err := store.ListRoleBindings(ctx, db, s.DB.Driver())
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	items := make([]RoleViewDTO, 0, len(views))
	for _, v := range views {
		items = append(items, roleViewDTO(v))
	}
	RespondOK(c, http.StatusOK, gin.H{"items": items, "next_cursor": nil})
}

type grantInput struct {
	Action    string  `json:"action"`
	ProjectID string  `json:"project_id"`
	IDC       string  `json:"idc_id"`
	TargetID  string  `json:"target_id"`
	ExpiresAt *string `json:"expires_at"`
}

type roleUpdateRequest struct {
	Role   *string       `json:"role"`
	Grants *[]grantInput `json:"grants"`
}

// UpdateRole handles PUT /api/v1/roles/{id}.
func (s *AuthService) UpdateRole(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "role id is required", nil, false)
		return
	}
	if err := s.AuthorizeTargets(c, access.ActionRolesManage, []access.Target{{Kind: access.TargetRole, ID: id}}); err != nil {
		s.RespondPolicyError(c, err, false)
		return
	}
	expectedRaw := c.GetHeader("If-Match")
	expected, err := access.ParseInt64(strings.Trim(expectedRaw, `"`))
	if err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "If-Match header with the current auth_version is required", map[string]string{"version": "required"}, false)
		return
	}
	var req roleUpdateRequest
	if err := decodeJSONBody(c.Request.Body, &req); err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid role update request", nil, false)
		return
	}
	if req.Role == nil && req.Grants == nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "role or grants must be provided", nil, false)
		return
	}
	if req.Role != nil && !access.IsKnownRole(*req.Role) {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "unknown role", map[string]string{"role": "must be admin, dba or readonly"}, false)
		return
	}
	now := s.now()
	var newGrants []store.GrantScope
	if req.Grants != nil {
		for i, gi := range *req.Grants {
			if gi.Action != "*" && !access.IsKnownAction(gi.Action) {
				RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid grant action", map[string]string{"grants": fmt.Sprintf("index %d has unknown action", i)}, false)
				return
			}
			if len(gi.ProjectID) > 64 || len(gi.IDC) > 64 || len(gi.TargetID) > 64 {
				RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "grant field too long", map[string]string{"grants": fmt.Sprintf("index %d", i)}, false)
				return
			}
			var expiresAt *time.Time
			if gi.ExpiresAt != nil && strings.TrimSpace(*gi.ExpiresAt) != "" {
				t, err := time.Parse(time.RFC3339, strings.TrimSpace(*gi.ExpiresAt))
				if err != nil {
					RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid grant expires_at", map[string]string{"grants": fmt.Sprintf("index %d expires_at must be RFC3339", i)}, false)
					return
				}
				if !t.After(now) {
					RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "grant expiry must be in the future", map[string]string{"grants": fmt.Sprintf("index %d expires_at", i)}, false)
					return
				}
				utc := t.UTC().Truncate(time.Microsecond)
				expiresAt = &utc
			}
			newGrants = append(newGrants, store.GrantScope{
				Action:    gi.Action,
				ProjectID: gi.ProjectID,
				IDCID:     gi.IDC,
				TargetID:  gi.TargetID,
				ExpiresAt: expiresAt,
				CreatedAt: now,
			})
		}
	}
	db := currentDB(c)
	subject, _ := currentSubject(c)
	if db == nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	driver := s.DB.Driver()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	defer func() { _ = tx.Rollback() }()
	existing, err := store.GetRoleBinding(ctx, tx, driver, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "role binding not found", nil, false)
			return
		}
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if existing.AuthVersion != expected {
		_ = tx.Rollback()
		s.writeAuditSeparate(c, db, &subject, auditActionRoleUpdate, id, access.TargetRole, "", "", store.AuditDenied, "VERSION_CONFLICT")
		RespondError(c, http.StatusConflict, "VERSION_CONFLICT", "role binding version is stale", map[string]string{"version": strconv.FormatInt(existing.AuthVersion, 10)}, false)
		return
	}
	newName := existing.Name
	if req.Role != nil {
		newName = *req.Role
	}
	updated, err := store.UpdateRoleBindingVersioned(ctx, tx, driver, id, newName, expected, now)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			_ = tx.Rollback()
			s.writeAuditSeparate(c, db, &subject, auditActionRoleUpdate, id, access.TargetRole, "", "", store.AuditDenied, "VERSION_CONFLICT")
			RespondError(c, http.StatusConflict, "VERSION_CONFLICT", "role binding version is stale", nil, false)
			return
		}
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if req.Grants != nil {
		if err := store.ReplaceGrants(ctx, tx, driver, existing.AccountID, newGrants, now); err != nil {
			RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
			return
		}
	}
	account, err := store.GetAccountByID(ctx, tx, driver, existing.AccountID)
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	grants, err := store.ListGrantsByAccount(ctx, tx, driver, existing.AccountID)
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	evt := &store.AuditEvent{
		RequestID:  RequestID(c),
		ActorID:    subject.ID,
		ActorName:  subject.Username,
		Action:     auditActionRoleUpdate,
		TargetID:   id,
		TargetType: access.TargetRole,
		Result:     store.AuditSuccess,
		OccurredAt: now,
	}
	if err := store.InsertAuditEvent(ctx, tx, driver, evt); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	if err := tx.Commit(); err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	view := RoleViewDTO{
		ID:              updated.ID,
		AccountID:       updated.AccountID,
		Username:        account.Username,
		Role:            updated.Name,
		AuthVersion:     updated.AuthVersion,
		AccountDisabled: account.Disabled,
		Grants:          storeGrantDTOs(grants),
		CreatedAt:       updated.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:       updated.UpdatedAt.UTC().Format(time.RFC3339),
	}
	RespondOK(c, http.StatusOK, view)
}

// Audit handlers -----------------------------------------------------------

type auditCursor struct {
	Time        string `json:"t"`
	ID          string `json:"id"`
	Fingerprint string `json:"f"`
}

func auditCursorFingerprint(subjectID, requestID, targetID string) string {
	sum := sha256.Sum256([]byte(subjectID + "\x00" + requestID + "\x00" + targetID))
	return hex.EncodeToString(sum[:16])
}

func encodeAuditCursor(t time.Time, id, fingerprint string) string {
	raw, _ := json.Marshal(auditCursor{Time: t.UTC().Format(time.RFC3339Nano), ID: id, Fingerprint: fingerprint})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeAuditCursor(raw, fingerprint string) (time.Time, string, error) {
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return time.Time{}, "", err
	}
	var cur auditCursor
	if err := json.Unmarshal(data, &cur); err != nil {
		return time.Time{}, "", err
	}
	if cur.Fingerprint != fingerprint || cur.ID == "" || cur.Time == "" {
		return time.Time{}, "", errors.New("cursor does not match query scope")
	}
	t, err := time.Parse(time.RFC3339Nano, cur.Time)
	if err != nil {
		return time.Time{}, "", err
	}
	return t.UTC(), cur.ID, nil
}

// ListAuditEvents handles GET /api/v1/audit-events.
func (s *AuthService) ListAuditEvents(c *gin.Context) {
	subject, ok := currentSubject(c)
	if !ok {
		RespondError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
		return
	}
	requestID := strings.TrimSpace(c.Query("request_id"))
	targetID := strings.TrimSpace(c.Query("target_id"))
	limit := 50
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "limit must be between 1 and 200", map[string]string{"limit": "range 1-200"}, false)
			return
		}
		limit = n
	}
	fingerprint := auditCursorFingerprint(subject.ID, requestID, targetID)
	var (
		beforeTime *time.Time
		beforeID   string
	)
	if raw := strings.TrimSpace(c.Query("cursor")); raw != "" {
		t, id, err := decodeAuditCursor(raw, fingerprint)
		if err != nil {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_CURSOR", "cursor is invalid or expired", map[string]string{"cursor": "must be reused with the same query and identity"}, false)
			return
		}
		beforeTime = &t
		beforeID = id
	}
	visibility := access.VisibilityFor(subject, access.ActionAuditRead, s.now())
	scope := store.AuditScope{Unrestricted: visibility.Unrestricted}
	for _, cl := range visibility.Clauses {
		scope.Clauses = append(scope.Clauses, store.AuditClause{IDC: cl.IDC, ProjectID: cl.ProjectID, TargetID: cl.TargetID})
	}
	if !scope.Unrestricted && len(scope.Clauses) == 0 {
		RespondOK(c, http.StatusOK, gin.H{"items": []AuditEventDTO{}, "next_cursor": nil})
		return
	}
	db := currentDB(c)
	if db == nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	rows, err := store.ListAuditEvents(ctx, db, s.DB.Driver(), store.AuditFilter{
		RequestID:  requestID,
		TargetID:   targetID,
		Limit:      limit + 1,
		BeforeTime: beforeTime,
		BeforeID:   beforeID,
		Scope:      scope,
	})
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	var nextCursor any
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		nextCursor = encodeAuditCursor(last.OccurredAt, last.ID, fingerprint)
	}
	items := make([]AuditEventDTO, 0, len(rows))
	for _, e := range rows {
		items = append(items, AuditEventDTO{
			ID:         e.ID,
			RequestID:  e.RequestID,
			ActorID:    e.ActorID,
			ActorName:  e.ActorName,
			Action:     e.Action,
			TargetID:   e.TargetID,
			TargetType: e.TargetType,
			IDC:        e.IDC,
			ProjectID:  e.ProjectID,
			Result:     e.Result,
			ReasonCode: e.ReasonCode,
			OccurredAt: e.OccurredAt.UTC().Format(time.RFC3339Nano),
		})
	}
	RespondOK(c, http.StatusOK, gin.H{"items": items, "next_cursor": nextCursor})
}

// SortedActionNames returns sorted keys of a grant action set (helper for
// deterministic outputs).
func SortedActionNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
