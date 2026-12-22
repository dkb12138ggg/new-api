package router

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// accessTokenExemptRoutes are /api routes that never reach dashboard
// authentication, so a personal access token has no rule to satisfy there.
var accessTokenExemptRoutes = []string{
	// Anonymous pages and setup.
	"GET /api/setup",
	"POST /api/setup",
	"GET /api/status",
	"GET /api/uptime/status",
	"GET /api/notice",
	"GET /api/user-agreement",
	"GET /api/privacy-policy",
	"GET /api/about",
	"GET /api/home_page_content",
	"GET /api/ratio_config",
	"GET /api/user/groups",

	// Anonymous account entry points.
	"GET /api/verification",
	"GET /api/reset_password",
	"POST /api/user/reset",
	"POST /api/user/register",
	"GET /api/user/login/encryption-key",
	"POST /api/user/login",
	"POST /api/user/login/2fa",
	"POST /api/user/login/verify",
	"POST /api/user/login/passkey/begin",
	"POST /api/user/login/passkey/finish",
	"POST /api/user/passkey/login/begin",
	"POST /api/user/passkey/login/finish",
	"GET /api/oauth/wechat",
	"GET /api/oauth/telegram/login",
	"GET /api/oauth/telegram/bind/:flow_token",

	// Browser session cookie endpoints.
	"POST /api/user/auth/refresh",
	"POST /api/user/auth/logout",

	// Payment callbacks.
	"POST /api/stripe/webhook",
	"POST /api/creem/webhook",
	"POST /api/waffo/webhook",
	"POST /api/waffo-pancake/webhook/:env",
	"GET /api/user/epay/notify",
	"POST /api/user/epay/notify",
	"GET /api/subscription/epay/notify",
	"POST /api/subscription/epay/notify",
	"GET /api/subscription/epay/return",
	"POST /api/subscription/epay/return",

	// API key authentication (TokenAuthReadOnly).
	"GET /api/usage/token/",
	"GET /api/log/token",
}

// accessTokenHelperRoutes are declared through handlePermissionRoute outside
// channelPermissionRoutes.
var accessTokenHelperRoutes = map[string]authz.Permission{
	"GET /api/task_plugin_options": authz.TaskPluginBind,
	"GET /api/audit":               authz.AuditRead,
}

func newAccessTokenScopeTestEngine(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	// A permission route that is also in the static table panics here.
	require.NotPanics(t, func() {
		SetApiRouter(engine)
		SetDashboardRouter(engine)
		SetRelayRouter(engine)
		SetTaskPluginProtocolRouter(engine)
		SetVideoRouter(engine)
		SetTaskRouter(engine)
	})
	return engine
}

func TestAccessTokenRouteRulesCoverEveryDashboardRoute(t *testing.T) {
	engine := newAccessTokenScopeTestEngine(t)
	exempt := map[string]bool{}
	for _, key := range accessTokenExemptRoutes {
		exempt[key] = true
	}
	registered := map[string]bool{}
	panel := map[string]bool{}
	for _, route := range engine.Routes() {
		if !strings.HasPrefix(route.Path, "/api/") && !strings.HasPrefix(route.Path, "/pg/") {
			continue
		}
		key := route.Method + " " + route.Path
		registered[key] = true
		if !exempt[key] {
			panel[key] = true
		}
	}
	for _, key := range accessTokenExemptRoutes {
		assert.True(t, registered[key], "exempt route %s is no longer registered", key)
	}

	declared := map[string]int{}
	for _, key := range middleware.AccessTokenRouteRuleKeys() {
		declared[key]++
	}
	for key := range panel {
		assert.Equal(t, 1, declared[key], "panel route %s must be declared exactly once", key)
	}
	for key := range declared {
		assert.True(t, panel[key], "declared route %s is not a registered panel route", key)
	}

	permissionRoutes := map[string]authz.Permission{}
	for _, route := range channelPermissionRoutes {
		permissionRoutes[route.method+" "+joinPaths("/api/channel", route.path)] = route.permission
	}
	for key, permission := range accessTokenHelperRoutes {
		permissionRoutes[key] = permission
	}
	for key, permission := range permissionRoutes {
		rule, ok := middleware.AccessTokenRouteRule(key)
		require.True(t, ok, key)
		assert.Equal(t, "scope", rule.Kind(), key)
		assert.Equal(t, service.AccessTokenScopeOf(permission), rule.Scope(), key)
	}
}

func TestDashboardLogStatisticsRequireAdminReadAccess(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserAccessToken{}, &model.UserSession{}, &model.AuditLog{}, &model.PerfMetric{}, &model.Log{}, &model.Option{}))
	engine := gin.New()
	SetApiRouter(engine)
	for _, tc := range []struct {
		name, scope          string
		role, want, wantSelf int
	}{
		{"guest", "", 0, http.StatusUnauthorized, http.StatusUnauthorized},
		{"member", "log:read", common.RoleCommonUser, http.StatusForbidden, http.StatusForbidden},
		{"my-usage", "usage:read", common.RoleCommonUser, http.StatusForbidden, http.StatusOK},
		{"admin-profile", "profile:read", common.RoleAdminUser, http.StatusForbidden, http.StatusForbidden},
		{"admin-log", "log:read", common.RoleAdminUser, http.StatusOK, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var authorization string
			if tc.role != 0 {
				user := model.User{Username: tc.name, AffCode: tc.name, Role: tc.role, Group: "default", Status: common.UserStatusEnabled, AuthVersion: 1}
				require.NoError(t, model.DB.Create(&user).Error)
				suffix, err := common.GenerateRandomCharsKey(43)
				require.NoError(t, err)
				raw := model.AccessTokenPrefix + suffix
				token := model.UserAccessToken{Name: tc.name, TokenHash: model.AccessTokenFingerprint(raw), TokenHint: model.AccessTokenHint(raw)}
				require.NoError(t, token.SetScopes([]string{tc.scope}))
				require.NoError(t, model.CreateUserAccessToken(user.Id, &token, service.AccessTokenMaxPerUser))
				authorization = "Bearer " + raw
				if tc.scope == "log:read" {
					now := time.Now()
					session := model.UserSession{SID: tc.name + "-session", UserID: user.Id, UserAuthVersion: 1,
						Version: 1, Status: model.UserSessionStatusActive, ExpiresAt: now.Add(time.Hour).Unix()}
					require.NoError(t, model.DB.Create(&session).Error)
					token, _, err := service.IssueAccessToken(service.AuthIdentity{UserID: user.Id, SessionID: session.SID, UserAuthVersion: 1, SessionVersion: 1})
					require.NoError(t, err)
					request := httptest.NewRequest(http.MethodGet, "/api/log/20261202000000example/payload", nil)
					request.Header.Set("Authorization", "Bearer "+token)
					response := httptest.NewRecorder()
					engine.ServeHTTP(response, request)
					if tc.role == common.RoleAdminUser {
						// The handler validates the required user_id after authorization.
						assert.Equal(t, http.StatusBadRequest, response.Code)
					} else {
						assert.Equal(t, http.StatusForbidden, response.Code)
					}
				}
			}
			payloadRequest := httptest.NewRequest(http.MethodGet, "/api/log/20261202000000example/payload?user_id=42", nil)
			if authorization != "" {
				payloadRequest.Header.Set("Authorization", authorization)
			}
			payloadResponse := httptest.NewRecorder()
			engine.ServeHTTP(payloadResponse, payloadRequest)
			if authorization == "" {
				assert.Equal(t, http.StatusUnauthorized, payloadResponse.Code)
			} else {
				assert.Equal(t, http.StatusForbidden, payloadResponse.Code)
			}
			assert.Contains(t, payloadResponse.Header().Get("Cache-Control"), "no-store")

			for path, want := range map[string]int{
				"/api/log/resolve-key":      tc.want,
				"/api/log/self/resolve-key": tc.wantSelf,
			} {
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"key":"sk-unknown"}`))
				req.Header.Set("Authorization", authorization)
				recorder := httptest.NewRecorder()
				engine.ServeHTTP(recorder, req)
				assert.Equal(t, want, recorder.Code, path)
				assert.Contains(t, recorder.Header().Get("Cache-Control"), "no-store", path)
				if want == http.StatusOK {
					assert.Contains(t, recorder.Body.String(), "No keys found", path)
				}
			}

			for _, path := range []string{"/api/data/perf-metrics/summary", "/api/log/token-usage?days=1"} {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				if authorization != "" {
					req.Header.Set("Authorization", authorization)
				}
				recorder := httptest.NewRecorder()
				engine.ServeHTTP(recorder, req)
				assert.Equal(t, tc.want, recorder.Code, path)
				assert.Contains(t, recorder.Header().Get("Cache-Control"), "no-store", path)
				if tc.want == http.StatusOK {
					assert.Contains(t, recorder.Body.String(), `"success":true`, path)
				}
			}
		})
	}
}

func TestPayloadArchiveHasAnIndependentRateLimit(t *testing.T) {
	setupRelayRouterTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.UserSession{}, &model.Log{}, &model.Option{}))
	t.Setenv("PAYLOAD_ARCHIVE_RATE_LIMIT", "4")
	t.Setenv("PAYLOAD_ARCHIVE_RATE_LIMIT_DURATION", "37")
	previousEnabled, previousLimit, previousDuration := common.SearchRateLimitEnable, common.SearchRateLimitNum, common.SearchRateLimitDuration
	common.SearchRateLimitEnable, common.SearchRateLimitNum, common.SearchRateLimitDuration = true, 1, 60
	t.Cleanup(func() {
		common.SearchRateLimitEnable, common.SearchRateLimitNum, common.SearchRateLimitDuration = previousEnabled, previousLimit, previousDuration
	})

	redisServer := miniredis.RunT(t)
	redisClient := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	previousRedisClient := common.RDB
	common.RedisEnabled, common.RDB = true, redisClient
	t.Cleanup(func() {
		common.RedisEnabled, common.RDB = false, previousRedisClient
		_ = redisClient.Close()
	})

	user := model.User{Username: "archive-admin", AffCode: "archive-admin", Role: common.RoleAdminUser, Group: "default", Status: common.UserStatusEnabled, AuthVersion: 1}
	require.NoError(t, model.DB.Create(&user).Error)
	session := model.UserSession{SID: "archive-admin-session", UserID: user.Id, UserAuthVersion: 1,
		Version: 1, Status: model.UserSessionStatusActive, ExpiresAt: time.Now().Add(time.Hour).Unix()}
	require.NoError(t, model.DB.Create(&session).Error)
	token, _, err := service.IssueAccessToken(service.AuthIdentity{UserID: user.Id, SessionID: session.SID, UserAuthVersion: 1, SessionVersion: 1})
	require.NoError(t, err)

	engine := gin.New()
	SetApiRouter(engine)
	get := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		engine.ServeHTTP(response, request)
		return response
	}
	const search = "/api/log/token-usage?days=1"
	const payload = "/api/log/20261202000000example/payload"
	require.Equal(t, http.StatusOK, get(search).Code)
	require.Equal(t, http.StatusTooManyRequests, get(search).Code)
	for range 4 {
		// Missing user_id reaches the handler without requiring an S3 bucket.
		require.Equal(t, http.StatusBadRequest, get(payload).Code)
	}
	limited := get(payload)
	assert.Equal(t, http.StatusTooManyRequests, limited.Code)
	assert.Equal(t, "37", limited.Header().Get("Retry-After"))
}

func TestAccessTokenCatalogCoversEveryPermission(t *testing.T) {
	catalog := service.AccessTokenCatalog(1, common.RoleRootUser)
	scopes := map[string]bool{}
	resources := map[string]int{}
	for _, group := range catalog {
		for _, resource := range group.Resources {
			resources[resource.Resource]++
			for _, action := range resource.Actions {
				scopes[resource.Resource+":"+action.Action] = true
			}
		}
	}
	for _, permission := range authz.AllPermissions() {
		assert.True(t, scopes[service.AccessTokenScopeOf(permission)], "root catalog lacks %s", service.AccessTokenScopeOf(permission))
	}
	for resource, count := range resources {
		assert.Equal(t, 1, count, "resource %s appears in more than one catalog entry", resource)
	}
}

func TestAccessTokenVerificationScopesAreAllListed(t *testing.T) {
	files, err := filepath.Glob("../service/*.go")
	require.NoError(t, err)
	fileSet := token.NewFileSet()
	var scopes []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fileSet, file, nil, 0)
		require.NoError(t, err)
		for _, declaration := range parsed.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.CONST {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					if !strings.HasPrefix(name.Name, "VerificationScope") || i >= len(value.Values) {
						continue
					}
					literal, ok := value.Values[i].(*ast.BasicLit)
					require.True(t, ok, name.Name)
					scope, err := strconv.Unquote(literal.Value)
					require.NoError(t, err)
					scopes = append(scopes, scope)
				}
			}
		}
	}
	require.NotEmpty(t, scopes)
	for _, scope := range scopes {
		_, listed := service.AccessTokenVerificationScope(scope)
		assert.True(t, listed, "verification scope %s has no access token rule", scope)
	}
}
