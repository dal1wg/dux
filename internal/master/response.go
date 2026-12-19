package master

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

const requestIDContextKey = "dux.request_id"

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

var requestCounter atomic.Uint64

// APIError is the REST v1 error object.
type APIError struct {
	Code      string            `json:"code"`
	Message   string            `json:"message"`
	Fields    map[string]string `json:"fields,omitempty"`
	Retryable bool              `json:"retryable"`
}

// Envelope is the standard REST v1 response body.
type Envelope struct {
	Data      any       `json:"data,omitempty"`
	Error     *APIError `json:"error,omitempty"`
	RequestID string    `json:"request_id"`
}

// RequestID returns the request correlation ID for the current request.
func RequestID(c *gin.Context) string {
	if v, ok := c.Get(requestIDContextKey); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// RequestIDMiddleware assigns a request_id, echoes it in X-Request-ID and
// makes it available to handlers and logs.
func RequestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		rid := strings.TrimSpace(c.GetHeader("X-Request-ID"))
		if !requestIDPattern.MatchString(rid) {
			rid = newRequestID()
		}
		c.Set(requestIDContextKey, rid)
		c.Header("X-Request-ID", rid)
		c.Next()
	}
}

func newRequestID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return "req-" + hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("req-%d-%d", time.Now().UnixNano(), requestCounter.Add(1))
}

// RespondOK writes a 2xx envelope.
func RespondOK(c *gin.Context, status int, data any) {
	c.JSON(status, Envelope{Data: data, RequestID: RequestID(c)})
}

// RespondError writes a REST v1 error envelope.
func RespondError(c *gin.Context, status int, code, message string, fields map[string]string, retryable bool) {
	c.JSON(status, Envelope{
		Error: &APIError{
			Code:      code,
			Message:   message,
			Fields:    fields,
			Retryable: retryable,
		},
		RequestID: RequestID(c),
	})
}

// AbortError writes an error envelope and aborts the middleware chain.
func AbortError(c *gin.Context, status int, code, message string, fields map[string]string, retryable bool) {
	RespondError(c, status, code, message, fields, retryable)
	c.Abort()
}

// ErrUnauthenticated is returned by guards when no valid session is present.
var ErrUnauthenticated = errors.New("unauthenticated")

// ErrForbidden is returned by guards when a known identity lacks a permission.
var ErrForbidden = errors.New("forbidden")

// Guard is a per-route authorization middleware factory.
type Guard func(action string) gin.HandlerFunc

// DenyAllGuard protects routes until a real authentication mechanism is wired
// in; every request is rejected with 401 UNAUTHENTICATED.
func DenyAllGuard() Guard {
	return func(string) gin.HandlerFunc {
		return func(c *gin.Context) {
			AbortError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
		}
	}
}

// NewRouter builds the base Gin engine with safe defaults, request IDs and
// REST v1 error handlers.
func NewRouter() *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	_ = r.SetTrustedProxies(nil)
	r.Use(RequestIDMiddleware())
	r.Use(gin.Recovery())
	r.HandleMethodNotAllowed = true
	r.NoRoute(func(c *gin.Context) {
		RespondError(c, http.StatusNotFound, "NOT_FOUND", "resource not found", nil, false)
	})
	r.NoMethod(func(c *gin.Context) {
		RespondError(c, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed", nil, false)
	})
	return r
}
