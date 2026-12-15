package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"

	"github.com/prefeitura-rio/app-rmi/internal/config"
	"github.com/prefeitura-rio/app-rmi/internal/models"
	"github.com/prefeitura-rio/app-rmi/internal/observability"
)

// Heimdall roles that allow the SEOP inspection agents to read Mobilidade
// (CadMicro) registrations of any citizen. The two cadmicro roles are equivalent
// for now (read only).
const (
	RoleCadmicroAdmin  = "cadmicro:admin"
	RoleCadmicroEditor = "cadmicro:editor"
)

var mobilidadeInspectorRoles = map[string]struct{}{
	"admin":            {},
	"superadmin":       {},
	RoleCadmicroAdmin:  {},
	RoleCadmicroEditor: {},
}

// HasMobilidadeInspectorRole reports whether one of the Heimdall roles allows reading
// the Mobilidade inspection routes.
func HasMobilidadeInspectorRole(roles []string) bool {
	for _, r := range roles {
		if _, ok := mobilidadeInspectorRoles[r]; ok {
			return true
		}
	}
	return false
}

const (
	heimdallUsersMePath       = "/api/v1/users/me"
	heimdallRequestTimeout    = 3 * time.Second
	heimdallMaxResponseBytes  = 1 << 20
	inspectorCacheAllowedTTL  = 60 * time.Second
	inspectorCacheDeniedTTL   = 10 * time.Second
	inspectorCacheMaxEntries  = 10000
	heimdallMaxIdleConnsHost  = 50
	heimdallIdleConnTimeout   = 90 * time.Second
	heimdallUnavailableReason = "heimdall unavailable"
)

// errHeimdallUnauthorized means Heimdall rejected the bearer token itself.
var errHeimdallUnauthorized = errors.New("heimdall rejected the token")

type inspectorDecision struct {
	allowed bool
	expires time.Time
}

// MobilidadeInspectorResolver asks Heimdall whether the bearer token belongs to a
// Mobilidade inspector. Answers are cached in memory for a short time, keyed by the
// SHA-256 of the token (never the token itself), and concurrent lookups for the same
// token share one HTTP call. Errors are never cached.
type MobilidadeInspectorResolver struct {
	client     *http.Client
	baseURL    func() string
	now        func() time.Time
	allowedTTL time.Duration
	deniedTTL  time.Duration
	maxEntries int

	mu    sync.Mutex
	cache map[string]inspectorDecision
	group singleflight.Group
}

// NewMobilidadeInspectorResolver builds a resolver that reads the Heimdall base URL
// from the application config on every lookup.
func NewMobilidadeInspectorResolver() *MobilidadeInspectorResolver {
	return &MobilidadeInspectorResolver{
		client: &http.Client{
			Timeout: heimdallRequestTimeout,
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				MaxIdleConns:        heimdallMaxIdleConnsHost * 2,
				MaxIdleConnsPerHost: heimdallMaxIdleConnsHost,
				IdleConnTimeout:     heimdallIdleConnTimeout,
				ForceAttemptHTTP2:   true,
			},
			// A redirect would resend the bearer token to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		baseURL: func() string {
			if config.AppConfig == nil {
				return ""
			}
			return config.AppConfig.HeimdallBaseURL
		},
		now:        time.Now,
		allowedTTL: inspectorCacheAllowedTTL,
		deniedTTL:  inspectorCacheDeniedTTL,
		maxEntries: inspectorCacheMaxEntries,
		cache:      make(map[string]inspectorDecision),
	}
}

var defaultInspectorResolver = NewMobilidadeInspectorResolver()

func tokenCacheKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// IsInspector reports whether the token holder has an inspector role in Heimdall.
// tokenExp (unix seconds, 0 when unknown) caps how long a positive answer is kept.
func (r *MobilidadeInspectorResolver) IsInspector(ctx context.Context, token string, tokenExp int64) (bool, error) {
	key := tokenCacheKey(token)
	if allowed, ok := r.cached(key); ok {
		return allowed, nil
	}

	res, err, _ := r.group.Do(key, func() (interface{}, error) {
		// Detached from the request: one caller giving up must not fail the others.
		lookupCtx, cancel := context.WithTimeout(context.Background(), heimdallRequestTimeout)
		defer cancel()
		roles, err := r.fetchRoles(lookupCtx, token)
		if err != nil {
			return false, err
		}
		allowed := HasMobilidadeInspectorRole(roles)
		r.store(key, allowed, tokenExp)
		return allowed, nil
	})
	if err != nil {
		return false, err
	}
	return res.(bool), nil
}

func (r *MobilidadeInspectorResolver) cached(key string) (allowed, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, found := r.cache[key]
	if !found {
		return false, false
	}
	if !r.now().Before(d.expires) {
		delete(r.cache, key)
		return false, false
	}
	return d.allowed, true
}

func (r *MobilidadeInspectorResolver) store(key string, allowed bool, tokenExp int64) {
	now := r.now()
	ttl := r.deniedTTL
	if allowed {
		ttl = r.allowedTTL
	}
	expires := now.Add(ttl)
	if allowed && tokenExp > 0 {
		if exp := time.Unix(tokenExp, 0); exp.Before(expires) {
			expires = exp
		}
	}
	if !expires.After(now) {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cache) >= r.maxEntries {
		for k, d := range r.cache {
			if !now.Before(d.expires) {
				delete(r.cache, k)
			}
		}
		// Still full: drop an arbitrary entry; it is only a cache.
		for k := range r.cache {
			if len(r.cache) < r.maxEntries {
				break
			}
			delete(r.cache, k)
		}
	}
	r.cache[key] = inspectorDecision{allowed: allowed, expires: expires}
}

func (r *MobilidadeInspectorResolver) fetchRoles(ctx context.Context, token string) ([]string, error) {
	base := strings.TrimRight(strings.TrimSpace(r.baseURL()), "/")
	if base == "" {
		return nil, errors.New("heimdall base url not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+heimdallUsersMePath, nil)
	if err != nil {
		// The error text carries the URL, not user data, but keep it generic anyway.
		return nil, errors.New("heimdall request could not be built")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	resp, err := r.client.Do(req)
	if err != nil {
		// *url.Error repeats the request URL; the cause is what matters.
		var urlErr interface{ Unwrap() error }
		if errors.As(err, &urlErr) && urlErr.Unwrap() != nil {
			return nil, fmt.Errorf("heimdall request failed: %w", urlErr.Unwrap())
		}
		return nil, errors.New("heimdall request failed")
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, errHeimdallUnauthorized
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound:
		// Not a Heimdall user (or no access): no roles, not an outage.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, heimdallMaxResponseBytes))
		return nil, nil
	case resp.StatusCode != http.StatusOK:
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, heimdallMaxResponseBytes))
		return nil, fmt.Errorf("heimdall returned status %d", resp.StatusCode)
	}

	var body struct {
		Roles []string `json:"roles"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, heimdallMaxResponseBytes)).Decode(&body); err != nil {
		return nil, errors.New("heimdall response could not be decoded")
	}
	return body.Roles, nil
}

// RequireMobilidadeInspector lets only the SEOP inspection agents through: callers with
// RMI admin privileges in the JWT, or with admin, superadmin, cadmicro:admin or
// cadmicro:editor in Heimdall. It must run after AuthMiddleware.
//
// Fails closed: with Heimdall unreachable (or answering with an error) the response is
// 503 and nothing is let through; without HEIMDALL_BASE_URL only the JWT admins pass.
// The Heimdall lookup also validates the token, which AuthMiddleware only decodes.
func RequireMobilidadeInspector() gin.HandlerFunc {
	return requireMobilidadeInspector(defaultInspectorResolver)
}

func requireMobilidadeInspector(resolver *MobilidadeInspectorResolver) gin.HandlerFunc {
	return func(c *gin.Context) {
		claimsValue, exists := c.Get("claims")
		if !exists {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Claims not found"})
			c.Abort()
			return
		}
		claims, ok := claimsValue.(*models.JWTClaims)
		if !ok {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Invalid claims type"})
			c.Abort()
			return
		}

		if HasAdminPrivileges(claims) {
			c.Next()
			return
		}

		if strings.TrimSpace(resolver.baseURL()) == "" {
			observability.Logger().Warn("mobilidade inspection denied: HEIMDALL_BASE_URL is not configured")
			c.JSON(http.StatusForbidden, gin.H{"error": "Inspection privileges required"})
			c.Abort()
			return
		}

		token, _ := c.Get("bearer_token")
		bearer, _ := token.(string)
		if bearer == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Authorization header is required"})
			c.Abort()
			return
		}

		allowed, err := resolver.IsInspector(c.Request.Context(), bearer, claims.Exp)
		if err != nil {
			if errors.Is(err, errHeimdallUnauthorized) {
				c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid token"})
				c.Abort()
				return
			}
			observability.Logger().Error("mobilidade inspection role lookup failed",
				zap.String("reason", heimdallUnavailableReason),
				zap.Error(err))
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Authorization service unavailable"})
			c.Abort()
			return
		}
		if !allowed {
			c.JSON(http.StatusForbidden, gin.H{"error": "Inspection privileges required"})
			c.Abort()
			return
		}
		c.Next()
	}
}
