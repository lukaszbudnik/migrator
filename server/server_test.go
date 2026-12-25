package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/data"
	"github.com/lukaszbudnik/migrator/v5/metrics"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v5/types"
	"github.com/stretchr/testify/assert"
)

var (
	configFile          = "../test/migrator-postgresql.yaml"
	configFileOverrides = "../test/migrator-overrides.yaml"
)

func newTestRequestV1(method, url string, body io.Reader) (*http.Request, error) {
	versionURL := "/v1" + url
	return http.NewRequest(method, versionURL, body)
}

func newTestRequestV2(method, url string, body io.Reader) (*http.Request, error) {
	versionURL := "/v2" + url
	return http.NewRequest(method, versionURL, body)
}

func testSetupRouter(config *config.Config, newService Factory) *gin.Engine {
	versionInfo := &types.VersionInfo{Release: "GitRef", Sha: "GitSha", APIVersions: []types.APIVersion{types.APIV2}}
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	return SetupRouter(r, versionInfo, config, newNoopMetrics(), newService)
}

func testSetupRouterInDebug(config *config.Config, newService Factory) *gin.Engine {
	versionInfo := &types.VersionInfo{Release: "GitRef", Sha: "GitSha", APIVersions: []types.APIVersion{types.APIV2}}
	gin.SetMode(gin.DebugMode)
	r := gin.New()
	return SetupRouter(r, versionInfo, config, newNoopMetrics(), newService)
}

func TestGetDefaultPort(t *testing.T) {
	config, err := config.FromFile(configFile)
	assert.Nil(t, err)
	assert.Equal(t, "8080", GetPort(config))
}

func TestGetDefaultPortOverrides(t *testing.T) {
	config, err := config.FromFile(configFileOverrides)
	assert.Nil(t, err)
	assert.Equal(t, "8811", GetPort(config))
}

// section /

func TestRoot(t *testing.T) {
	config, err := config.FromFile(configFile)
	assert.Nil(t, err)

	router := testSetupRouter(config, nil)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json; charset=utf-8", w.Result().Header.Get("Content-Type"))
	assert.Equal(t, `{"release":"GitRef","sha":"GitSha","apiVersions":["v2"]}`, strings.TrimSpace(w.Body.String()))
}

func TestRootWithPathPrefix(t *testing.T) {
	config, err := config.FromFile(configFile)
	assert.Nil(t, err)

	config.PathPrefix = "/migrator"

	router := testSetupRouter(config, nil)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/migrator/", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json; charset=utf-8", w.Result().Header.Get("Content-Type"))
	assert.Equal(t, `{"release":"GitRef","sha":"GitSha","apiVersions":["v2"]}`, strings.TrimSpace(w.Body.String()))
}

// /metrics
func TestCreateRouterAndPrometheus(t *testing.T) {
	config, err := config.FromFile(configFile)
	assert.Nil(t, err)
	versionInfo := &types.VersionInfo{Release: "GitRef", Sha: "GitSha", APIVersions: []types.APIVersion{types.APIV2}}
	gin.SetMode(gin.ReleaseMode)
	router := CreateRouterAndPrometheus(versionInfo, config, newMockedService)
	assert.NotNil(t, router)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/metrics", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "text/plain; version=0.0.4; charset=utf-8; escaping=underscores", w.Result().Header.Get("Content-Type"))
	assert.Contains(t, w.Body.String(), "migrator_gin_info")
	assert.Contains(t, w.Body.String(), "migrator_gin_pending_migrations")
	assert.Contains(t, w.Body.String(), "migrator_gin_tenants_out_of_date")
	assert.Contains(t, w.Body.String(), "migrator_gin_tenants_failed")
}

// /health
func TestHealthCheck(t *testing.T) {
	config, err := config.FromFile(configFile)
	assert.Nil(t, err)

	router := testSetupRouter(config, newMockedService)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/health", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json; charset=utf-8", w.Result().Header.Get("Content-Type"))
	assert.Contains(t, w.Body.String(), `"status":"UP"`)
}

func TestHealthCheckServiceUnavailable(t *testing.T) {
	config, err := config.FromFile(configFile)
	assert.Nil(t, err)

	router := testSetupRouter(config, newMockedServiceHealthCheckError)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/health", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "application/json; charset=utf-8", w.Result().Header.Get("Content-Type"))
	assert.Contains(t, w.Body.String(), `"status":"DOWN"`)
}

// /v1 API

func TestConfigRoute(t *testing.T) {
	config, err := config.FromFile(configFile)
	assert.Nil(t, err)

	router := testSetupRouter(config, nil)

	w := httptest.NewRecorder()
	req, _ := newTestRequestV1("GET", "/config", nil)
	router.ServeHTTP(w, req)

	// v1 is now removed
	assert.Equal(t, http.StatusGone, w.Code)
}

// /v2 API

func TestConfigRouteV2(t *testing.T) {
	configObj, err := config.FromFile(configFile)
	assert.Nil(t, err)

	router := testSetupRouter(configObj, nil)

	w := httptest.NewRecorder()
	req, _ := newTestRequestV2("GET", "/config", nil)
	router.ServeHTTP(w, req)

	// gin uses custom YAML serialization
	actual, _ := config.FromBytes(w.Body.Bytes())

	// returns config
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/yaml; charset=utf-8", w.Result().Header.Get("Content-Type"))
	assert.Equal(t, configObj.String(), actual.String())
}

func TestGraphQLSchema(t *testing.T) {
	config, err := config.FromFile(configFile)
	assert.Nil(t, err)

	router := testSetupRouter(config, newMockedService)

	w := httptest.NewRecorder()
	req, _ := newTestRequestV2("GET", "/schema", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "text/plain; charset=utf-8", w.Result().Header.Get("Content-Type"))
	assert.Equal(t, strings.TrimSpace(data.SchemaDefinition), strings.TrimSpace(w.Body.String()))
}

func TestGraphQLQueryWithVariables(t *testing.T) {
	config, err := config.FromFile(configFile)
	assert.Nil(t, err)

	router := testSetupRouter(config, newMockedService)

	w := httptest.NewRecorder()
	req, _ := newTestRequestV2("POST", "/service", strings.NewReader(`
    {
      "query": "query SourceMigration($file: String!) { sourceMigration(file: $file) { name, migrationType, sourceDir, file } }",
      "operationName": "SourceMigration",
      "variables": { "file": "source/201602220001.sql" }
    }
  `))
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "application/json; charset=utf-8", w.Result().Header.Get("Content-Type"))
	assert.Equal(t, `{"data":{"sourceMigration":{"name":"201602220001.sql","migrationType":"SingleMigration","sourceDir":"source","file":"source/201602220001.sql"}}}`, strings.TrimSpace(w.Body.String()))
}

func TestGraphQLQueryError(t *testing.T) {
	config, err := config.FromFile(configFile)
	assert.Nil(t, err)

	router := testSetupRouter(config, newMockedService)

	w := httptest.NewRecorder()
	req, _ := newTestRequestV2("POST", "/service", strings.NewReader(`
    {
      "query": "query SourceMigration($file: String!) { sourceMigration(file: $file) { name, migrationType, sourceDir, file } }",
      "operationName": "SourceMigration",
    }
  `))
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "application/json; charset=utf-8", w.Result().Header.Get("Content-Type"))
	assert.Equal(t, `{"errors":[{"message":"Invalid request, please see documentation for valid JSON payload"}]}`, strings.TrimSpace(w.Body.String()))
}

func TestHealthCheckFactoryError(t *testing.T) {
	cfg, err := config.FromFile(configFile)
	assert.Nil(t, err)

	errFactory := func(context.Context, *config.Config, metrics.Metrics) (migrator.Service, error) {
		return nil, errors.New("factory init failed")
	}
	router := testSetupRouter(cfg, errFactory)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/health", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Contains(t, w.Body.String(), `"status":"DOWN"`)
	assert.Contains(t, w.Body.String(), "factory init failed")
}

func TestServiceHandlerFactoryError(t *testing.T) {
	cfg, err := config.FromFile(configFile)
	assert.Nil(t, err)

	errFactory := func(context.Context, *config.Config, metrics.Metrics) (migrator.Service, error) {
		return nil, errors.New("factory init failed")
	}
	router := testSetupRouter(cfg, errFactory)

	w := httptest.NewRecorder()
	req, _ := newTestRequestV2("POST", "/service", strings.NewReader(`{"query":"{ tenants { name } }"}`))
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "factory init failed")
}

func TestPanicHandlerGlobal(t *testing.T) {
	cfg, err := config.FromFile(configFile)
	assert.Nil(t, err)

	panicFactory := func(context.Context, *config.Config, metrics.Metrics) (migrator.Service, error) {
		panic(errors.New("unexpected non-string panic"))
	}
	router := testSetupRouterInDebug(cfg, panicFactory)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest("GET", "/health", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "application/json; charset=utf-8", w.Result().Header.Get("Content-Type"))
	assert.Equal(t, `{"errors":[{"message":"unexpected non-string panic"}]}`, strings.TrimSpace(w.Body.String()))
}

func TestServiceErrorGraphql(t *testing.T) {
	cfg, err := config.FromFile(configFile)
	assert.Nil(t, err)

	router := testSetupRouter(cfg, newMockedErrorService(0))

	w := httptest.NewRecorder()
	req, _ := newTestRequestV2("POST", "/service", strings.NewReader(`
    {
      "query": "query SourceMigration($file: String!) { sourceMigration(file: $file) { name, migrationType, sourceDir, file } }",
      "operationName": "SourceMigration",
      "variables": { "file": "source/201602220001.sql" }
    }
  `))
	router.ServeHTTP(w, req)

	body := w.Body.String()

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "application/json; charset=utf-8", w.Result().Header.Get("Content-Type"))
	assert.Contains(t, body, "mocked service: threshold 0 reached")
}

func TestDeprecationHeadersWithOldFields(t *testing.T) {
	config := &config.Config{
		SingleMigrations: []string{"public"},
		TenantSelectSQL:  "select name from tenants",
		TenantInsertSQL:  "insert into tenants (name) values (?)",
	}

	router := testSetupRouter(config, newMockedService)

	w := httptest.NewRecorder()
	req, _ := newTestRequestV2("GET", "/config", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "true", w.Header().Get("Deprecation"))
	assert.Equal(t, "Thu, 31 Dec 2026 23:59:59 GMT", w.Header().Get("Sunset"))
	assert.Contains(t, w.Header().Get("Warning"), "tenantSelectSQL and tenantInsertSQL are deprecated")
	assert.Contains(t, w.Header().Get("Warning"), "v2027.0.0")
}

func TestDeprecationHeadersWithNewFields(t *testing.T) {
	config := &config.Config{
		SingleMigrations: []string{"public"},
		TenantSelect:     "select name from tenants",
		TenantInsert:     "insert into tenants (name) values (?)",
	}

	router := testSetupRouter(config, newMockedService)

	w := httptest.NewRecorder()
	req, _ := newTestRequestV2("GET", "/config", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, w.Header().Get("Deprecation"))
	assert.Empty(t, w.Header().Get("Sunset"))
	assert.Empty(t, w.Header().Get("Warning"))
}

func TestDeprecationHeadersWithBothFields(t *testing.T) {
	config := &config.Config{
		SingleMigrations: []string{"public"},
		TenantSelect:     "select name from tenants",
		TenantInsert:     "insert into tenants (name) values (?)",
		TenantSelectSQL:  "old value",
		TenantInsertSQL:  "old value",
	}

	router := testSetupRouter(config, newMockedService)

	w := httptest.NewRecorder()
	req, _ := newTestRequestV2("GET", "/config", nil)
	router.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	// Should NOT show deprecation headers when new fields are present
	assert.Empty(t, w.Header().Get("Deprecation"))
	assert.Empty(t, w.Header().Get("Sunset"))
	assert.Empty(t, w.Header().Get("Warning"))
}

func TestServiceAndSchemaReusedAcrossRequests(t *testing.T) {
	cfg, err := config.FromFile(configFile)
	assert.Nil(t, err)

	calls := 0
	countingFactory := func(ctx context.Context, cfg *config.Config, met metrics.Metrics) (migrator.Service, error) {
		calls++
		return newMockedService(ctx, cfg, met)
	}
	router := testSetupRouter(cfg, countingFactory)

	for _, reqSpec := range []struct {
		method string
		path   string
		body   string
	}{
		{method: "GET", path: "/health"},
		{method: "POST", path: "/v2/service", body: `{"query":"{ tenants { name } }"}`},
		{method: "POST", path: "/v2/service", body: `{"query":"{ tenants { name } }"}`},
	} {
		w := httptest.NewRecorder()
		var body io.Reader
		if reqSpec.body != "" {
			body = strings.NewReader(reqSpec.body)
		}
		req, _ := http.NewRequest(reqSpec.method, reqSpec.path, body)
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	}
	assert.Equal(t, 1, calls)
}

func TestSetupRouterWithCloseAndConcurrentAccess(t *testing.T) {
	cfg, err := config.FromFile(configFile)
	assert.Nil(t, err)

	// Closing before any request initializes the service is a safe no-op.
	_, noopClose := SetupRouterWithClose(gin.New(), &types.VersionInfo{}, cfg, newNoopMetrics(), newMockedService)
	assert.NoError(t, noopClose())

	var created *mockedService
	var createCalls int
	factory := func(ctx context.Context, cfg *config.Config, met metrics.Metrics) (migrator.Service, error) {
		createCalls++
		created = &mockedService{errorThreshold: -1}
		return created, nil
	}

	router, closeFn := SetupRouterWithClose(gin.New(), &types.VersionInfo{}, cfg, newNoopMetrics(), factory)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			req, _ := http.NewRequest("GET", "/health", nil)
			router.ServeHTTP(w, req)
			assert.Equal(t, http.StatusOK, w.Code)
		}()
	}
	wg.Wait()

	assert.Equal(t, 1, createCalls)
	assert.NotNil(t, created)
	assert.Equal(t, 0, created.closed)

	assert.NoError(t, closeFn())
	assert.Equal(t, 1, created.closed)
	// Second close is idempotent
	assert.NoError(t, closeFn())
	assert.Equal(t, 1, created.closed)

	// Requests arriving after close() must fail with ErrClosed and never resurrect the service.
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("POST", "/v2/service", strings.NewReader(`{"query":"{ tenants { name } }"}`))
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), migrator.ErrClosed.Error())
	assert.Equal(t, 1, createCalls)
}
