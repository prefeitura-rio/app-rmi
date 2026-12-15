package middleware

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/prefeitura-rio/app-rmi/internal/models"
)

// fakeHeimdall answers GET /api/v1/users/me with the roles registered for each bearer
// token and counts the calls it receives.
type fakeHeimdall struct {
	server *httptest.Server
	calls  atomic.Int64

	mu     sync.Mutex
	roles  map[string][]string // token -> roles
	status map[string]int      // token -> forced HTTP status
	delay  time.Duration
}

func newFakeHeimdall(t *testing.T) *fakeHeimdall {
	t.Helper()
	f := &fakeHeimdall{roles: map[string][]string{}, status: map[string]int{}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		if r.URL.Path != "/api/v1/users/me" {
			http.NotFound(w, r)
			return
		}
		token := r.Header.Get("Authorization")
		f.mu.Lock()
		delay := f.delay
		status, forced := f.status[token]
		roles := f.roles[token]
		f.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		if forced {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"cpf":"11144477735","roles":[` + quoteJoin(roles) + `]}`))
	}))
	t.Cleanup(f.server.Close)
	return f
}

func quoteJoin(items []string) string {
	out := ""
	for i, it := range items {
		if i > 0 {
			out += ","
		}
		out += `"` + it + `"`
	}
	return out
}

func (f *fakeHeimdall) setRoles(token string, roles ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.roles["Bearer "+token] = roles
}

func (f *fakeHeimdall) setStatus(token string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status["Bearer "+token] = status
}

func inspectorRouter(resolver *MobilidadeInspectorResolver, claimsByToken map[string]*models.JWTClaims) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		// Stands in for AuthMiddleware: claims and bearer token in the context.
		token := c.GetHeader("Authorization")
		if len(token) > 7 {
			token = token[7:]
		}
		claims := claimsByToken[token]
		if claims != nil {
			c.Set("claims", claims)
			c.Set("bearer_token", token)
		}
		c.Next()
	})
	router.Use(requireMobilidadeInspector(resolver))
	router.GET("/inspect", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	return router
}

func callInspector(router *gin.Engine, token string) int {
	req, _ := http.NewRequest(http.MethodGet, "/inspect", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code
}

func newTestResolver(baseURL string) *MobilidadeInspectorResolver {
	r := NewMobilidadeInspectorResolver()
	r.baseURL = func() string { return baseURL }
	return r
}

func TestHasMobilidadeInspectorRole(t *testing.T) {
	for _, role := range []string{"admin", "superadmin", "cadmicro:admin", "cadmicro:editor"} {
		assert.True(t, HasMobilidadeInspectorRole([]string{"other", role}), role)
	}
	for _, roles := range [][]string{nil, {}, {"go:admin"}, {"busca:services:admin"}, {"cadmicro"}, {"cadmicro:viewer"}, {"Admin"}} {
		assert.False(t, HasMobilidadeInspectorRole(roles), "%v", roles)
	}
}

func TestRequireMobilidadeInspector_RolesFromHeimdall(t *testing.T) {
	heimdall := newFakeHeimdall(t)
	resolver := newTestResolver(heimdall.server.URL)

	claims := map[string]*models.JWTClaims{}
	allowed := map[string][]string{
		"t-admin":      {"admin"},
		"t-superadmin": {"superadmin"},
		"t-cad-admin":  {"cadmicro:admin"},
		"t-cad-editor": {"cadmicro:editor"},
	}
	for token, roles := range allowed {
		claims[token] = &models.JWTClaims{PreferredUsername: trustedTestCitizenCPF}
		heimdall.setRoles(token, roles...)
	}
	denied := map[string][]string{
		"t-go-admin":  {"go:admin"},
		"t-curriculo": {"go:curriculos:editor"},
		"t-none":      {},
	}
	for token, roles := range denied {
		claims[token] = &models.JWTClaims{PreferredUsername: trustedTestCitizenCPF}
		heimdall.setRoles(token, roles...)
	}
	router := inspectorRouter(resolver, claims)

	for token := range allowed {
		assert.Equal(t, http.StatusOK, callInspector(router, token), token)
	}
	for token := range denied {
		assert.Equal(t, http.StatusForbidden, callInspector(router, token), token)
	}
}

func TestRequireMobilidadeInspector_CitizenWithVehicleButNoRoleIsDenied(t *testing.T) {
	// A citizen with registered vehicles has no Heimdall role: 403 even for their own CPF.
	heimdall := newFakeHeimdall(t)
	heimdall.setRoles("citizen", "citizen")
	router := inspectorRouter(newTestResolver(heimdall.server.URL), map[string]*models.JWTClaims{
		"citizen": citizenLoginClaims("superapp", trustedTestCitizenCPF),
	})
	assert.Equal(t, http.StatusForbidden, callInspector(router, "citizen"))
}

func TestRequireMobilidadeInspector_RMIAdminSkipsHeimdall(t *testing.T) {
	heimdall := newFakeHeimdall(t)
	adminClaims := &models.JWTClaims{PreferredUsername: trustedTestOtherCPF}
	adminClaims.RealmAccess.Roles = []string{"rmi-admin"}
	router := inspectorRouter(newTestResolver(heimdall.server.URL), map[string]*models.JWTClaims{"rmi": adminClaims})

	assert.Equal(t, http.StatusOK, callInspector(router, "rmi"))
	assert.Zero(t, heimdall.calls.Load(), "JWT admins do not need Heimdall")
}

func TestRequireMobilidadeInspector_NoClaimsIsUnauthorized(t *testing.T) {
	router := inspectorRouter(newTestResolver("http://127.0.0.1:1"), map[string]*models.JWTClaims{})
	assert.Equal(t, http.StatusUnauthorized, callInspector(router, ""))
	assert.Equal(t, http.StatusUnauthorized, callInspector(router, "unknown"))
}

func TestRequireMobilidadeInspector_HeimdallNotConfigured(t *testing.T) {
	claims := map[string]*models.JWTClaims{
		"citizen": citizenLoginClaims("superapp", trustedTestCitizenCPF),
	}
	router := inspectorRouter(newTestResolver(""), claims)
	assert.Equal(t, http.StatusForbidden, callInspector(router, "citizen"), "only JWT admins pass without Heimdall")
}

func TestRequireMobilidadeInspector_FailsClosedWhenHeimdallFails(t *testing.T) {
	heimdall := newFakeHeimdall(t)
	claims := map[string]*models.JWTClaims{}
	for _, token := range []string{"t-500", "t-502"} {
		claims[token] = citizenLoginClaims("superapp", trustedTestCitizenCPF)
	}
	heimdall.setStatus("t-500", http.StatusInternalServerError)
	heimdall.setStatus("t-502", http.StatusBadGateway)
	router := inspectorRouter(newTestResolver(heimdall.server.URL), claims)

	assert.Equal(t, http.StatusServiceUnavailable, callInspector(router, "t-500"))
	assert.Equal(t, http.StatusServiceUnavailable, callInspector(router, "t-502"))

	// Heimdall unreachable.
	heimdall.server.Close()
	claims["t-down"] = citizenLoginClaims("superapp", trustedTestCitizenCPF)
	assert.Equal(t, http.StatusServiceUnavailable, callInspector(router, "t-down"))
}

func TestRequireMobilidadeInspector_HeimdallTimeoutFailsClosed(t *testing.T) {
	heimdall := newFakeHeimdall(t)
	heimdall.setRoles("slow", "cadmicro:admin")
	heimdall.mu.Lock()
	heimdall.delay = 300 * time.Millisecond
	heimdall.mu.Unlock()

	resolver := newTestResolver(heimdall.server.URL)
	resolver.client.Timeout = 50 * time.Millisecond
	router := inspectorRouter(resolver, map[string]*models.JWTClaims{"slow": citizenLoginClaims("superapp", trustedTestCitizenCPF)})

	assert.Equal(t, http.StatusServiceUnavailable, callInspector(router, "slow"))
}

func TestRequireMobilidadeInspector_HeimdallStatusMapping(t *testing.T) {
	heimdall := newFakeHeimdall(t)
	claims := map[string]*models.JWTClaims{
		"t-401": citizenLoginClaims("superapp", trustedTestCitizenCPF),
		"t-404": citizenLoginClaims("superapp", trustedTestCitizenCPF),
		"t-403": citizenLoginClaims("superapp", trustedTestCitizenCPF),
	}
	heimdall.setStatus("t-401", http.StatusUnauthorized)
	heimdall.setStatus("t-404", http.StatusNotFound)
	heimdall.setStatus("t-403", http.StatusForbidden)
	router := inspectorRouter(newTestResolver(heimdall.server.URL), claims)

	assert.Equal(t, http.StatusUnauthorized, callInspector(router, "t-401"), "Heimdall rejects the token")
	assert.Equal(t, http.StatusForbidden, callInspector(router, "t-404"), "not a Heimdall user: no role")
	assert.Equal(t, http.StatusForbidden, callInspector(router, "t-403"))
}

func TestRequireMobilidadeInspector_CachesAnswersPerToken(t *testing.T) {
	heimdall := newFakeHeimdall(t)
	heimdall.setRoles("agent", "cadmicro:editor")
	heimdall.setRoles("citizen")
	claims := map[string]*models.JWTClaims{
		"agent":   citizenLoginClaims("portal", trustedTestOtherCPF),
		"citizen": citizenLoginClaims("superapp", trustedTestCitizenCPF),
	}
	router := inspectorRouter(newTestResolver(heimdall.server.URL), claims)

	for i := 0; i < 5; i++ {
		assert.Equal(t, http.StatusOK, callInspector(router, "agent"))
	}
	assert.EqualValues(t, 1, heimdall.calls.Load(), "five requests of one token cost one Heimdall call")

	// A different token does not reuse the answer (and is not allowed by it).
	assert.Equal(t, http.StatusForbidden, callInspector(router, "citizen"))
	assert.EqualValues(t, 2, heimdall.calls.Load())
	assert.Equal(t, http.StatusForbidden, callInspector(router, "citizen"))
	assert.EqualValues(t, 2, heimdall.calls.Load(), "denials are cached too")
}

func TestRequireMobilidadeInspector_CacheExpiresAndErrorsAreNotCached(t *testing.T) {
	heimdall := newFakeHeimdall(t)
	heimdall.setRoles("agent", "cadmicro:admin")
	resolver := newTestResolver(heimdall.server.URL)
	now := time.Now()
	resolver.now = func() time.Time { return now }
	router := inspectorRouter(resolver, map[string]*models.JWTClaims{
		"agent": citizenLoginClaims("portal", trustedTestOtherCPF),
	})

	assert.Equal(t, http.StatusOK, callInspector(router, "agent"))
	assert.Equal(t, http.StatusOK, callInspector(router, "agent"))
	assert.EqualValues(t, 1, heimdall.calls.Load())

	// The role was revoked in Heimdall: the cached answer ends after the TTL.
	heimdall.setRoles("agent")
	now = now.Add(inspectorCacheAllowedTTL + time.Second)
	assert.Equal(t, http.StatusForbidden, callInspector(router, "agent"))
	assert.EqualValues(t, 2, heimdall.calls.Load())

	// An outage is not cached: the next request asks again and recovers.
	heimdall.setStatus("agent", http.StatusInternalServerError)
	now = now.Add(inspectorCacheDeniedTTL + time.Second)
	assert.Equal(t, http.StatusServiceUnavailable, callInspector(router, "agent"))
	heimdall.mu.Lock()
	delete(heimdall.status, "Bearer agent")
	heimdall.mu.Unlock()
	heimdall.setRoles("agent", "cadmicro:admin")
	assert.Equal(t, http.StatusOK, callInspector(router, "agent"))
}

func TestMobilidadeInspectorResolver_PositiveAnswerNeverOutlivesTheToken(t *testing.T) {
	heimdall := newFakeHeimdall(t)
	heimdall.setRoles("agent", "cadmicro:admin")
	resolver := newTestResolver(heimdall.server.URL)
	now := time.Now()
	resolver.now = func() time.Time { return now }

	tokenExp := now.Add(5 * time.Second).Unix()
	ok, err := resolver.IsInspector(t.Context(), "agent", tokenExp)
	require.NoError(t, err)
	assert.True(t, ok)
	_, cached := resolver.cached(tokenCacheKey("agent"))
	assert.True(t, cached)

	now = now.Add(10 * time.Second) // past the token exp, well inside the 60 s TTL
	_, cached = resolver.cached(tokenCacheKey("agent"))
	assert.False(t, cached, "the cache stops at the token expiry")
}

func TestMobilidadeInspectorResolver_ConcurrentLookupsShareOneCall(t *testing.T) {
	heimdall := newFakeHeimdall(t)
	heimdall.setRoles("agent", "cadmicro:editor")
	heimdall.mu.Lock()
	heimdall.delay = 100 * time.Millisecond
	heimdall.mu.Unlock()
	resolver := newTestResolver(heimdall.server.URL)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := resolver.IsInspector(t.Context(), "agent", 0)
			assert.NoError(t, err)
			assert.True(t, ok)
		}()
	}
	wg.Wait()
	assert.EqualValues(t, 1, heimdall.calls.Load())
}

func TestMobilidadeInspectorResolver_CacheIsBoundedAndKeyedByHash(t *testing.T) {
	heimdall := newFakeHeimdall(t)
	resolver := newTestResolver(heimdall.server.URL)
	resolver.maxEntries = 3

	for _, token := range []string{"a", "b", "c", "d", "e"} {
		heimdall.setRoles(token, "cadmicro:editor")
		_, err := resolver.IsInspector(t.Context(), token, 0)
		require.NoError(t, err)
	}
	resolver.mu.Lock()
	defer resolver.mu.Unlock()
	assert.LessOrEqual(t, len(resolver.cache), 3)
	for key := range resolver.cache {
		assert.Len(t, key, 64, "keys are SHA-256 hex digests, never the token")
	}
}

func TestMobilidadeInspectorResolver_DoesNotFollowRedirects(t *testing.T) {
	// A redirect would resend the bearer token to another host.
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
	}))
	defer other.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/api/v1/users/me", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	resolver := newTestResolver(redirector.URL)
	_, err := resolver.IsInspector(t.Context(), "agent", 0)
	assert.Error(t, err, "a redirect is an unexpected answer: fail closed")
	assert.False(t, leaked.Load())
}
