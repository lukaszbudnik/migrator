package server

import (
	"context"
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/Depado/ginprom"
	"github.com/gin-gonic/gin"
	"github.com/graph-gophers/graphql-go"

	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/data"
	"github.com/lukaszbudnik/migrator/v5/metrics"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v5/types"
)

const (
	defaultPort     string = "8080"
	requestIDHeader string = "X-Request-ID"
)

// Factory creates a migrator.Service instance for handling requests.
type Factory func(ctx context.Context, config *config.Config, metrics metrics.Metrics) (migrator.Service, error)

type serviceHolder struct {
	mu         sync.RWMutex
	config     *config.Config
	metrics    metrics.Metrics
	newService Factory
	svc        migrator.Service
	schema     *graphql.Schema
	closed     bool
}

func (h *serviceHolder) get(ctx context.Context) (migrator.Service, *graphql.Schema, error) {
	h.mu.RLock()
	if h.closed {
		h.mu.RUnlock()
		return nil, nil, migrator.ErrClosed
	}
	if h.svc != nil && h.schema != nil {
		svc, schema := h.svc, h.schema
		h.mu.RUnlock()
		return svc, schema, nil
	}
	h.mu.RUnlock()

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil, migrator.ErrClosed
	}
	if h.svc != nil && h.schema != nil {
		return h.svc, h.schema, nil
	}
	svc, err := h.newService(context.WithoutCancel(ctx), h.config, h.metrics)
	if err != nil {
		return nil, nil, err
	}
	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(data.SchemaDefinition, &data.RootResolver{Service: svc}, opts...)
	h.svc = svc
	h.schema = schema
	return h.svc, h.schema, nil
}

func (h *serviceHolder) close() error {
	h.mu.Lock()
	h.closed = true
	svc := h.svc
	h.svc = nil
	h.schema = nil
	h.mu.Unlock()
	if svc == nil {
		return nil
	}
	return svc.Close()
}

type errorResponse struct {
	Errors []errorMessage `json:"errors"`
}

type errorMessage struct {
	Message string `json:"message"`
}

// GetPort gets the port from config or defaultPort
func GetPort(config *config.Config) string {
	if strings.TrimSpace(config.Port) == "" {
		return defaultPort
	}
	return config.Port
}

func requestIDHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		requestID := c.Request.Header.Get(requestIDHeader)
		if requestID == "" {
			requestID = fmt.Sprintf("%d", time.Now().UnixNano())
		}
		ctx := context.WithValue(c.Request.Context(), common.RequestIDKey{}, requestID)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

func logLevelHandler(config *config.Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), common.LogLevelKey{}, config.LogLevel)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

func recovery() gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if err := recover(); err != nil {
				common.LogPanic(c.Request.Context(), "Panic recovered: %v", err)
				if gin.IsDebugging() {
					debug.PrintStack()
				}
				errorMsg := errorMessage{fmt.Sprint(err)}
				c.AbortWithStatusJSON(http.StatusInternalServerError, errorResponse{Errors: []errorMessage{errorMsg}})
			}
		}()
		c.Next()
	}
}

func requestLoggerHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		common.LogInfo(c.Request.Context(), "clientIP=%v method=%v request=%v", c.ClientIP(), c.Request.Method, c.Request.URL.RequestURI())
		c.Next()
	}
}

func deprecationHeaderHandler(config *config.Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		// Check if deprecated config fields are being used
		if config.IsUsingDeprecatedTenantSelectSQL() || config.IsUsingDeprecatedTenantInsertSQL() {
			c.Header("Deprecation", "true")
			c.Header("Sunset", "Thu, 31 Dec 2026 23:59:59 GMT")
			c.Header("Warning", "299 - \"tenantSelectSQL and tenantInsertSQL are deprecated since v2025.1.0. Use tenantSelect and tenantInsert instead. These fields will be removed in v2027.0.0.\"")
		}
		c.Next()
	}
}

func makeHandler(holder *serviceHolder, handler func(*gin.Context, *serviceHolder)) gin.HandlerFunc {
	return func(c *gin.Context) {
		handler(c, holder)
	}
}

func configHandler(c *gin.Context, holder *serviceHolder) {
	c.YAML(200, holder.config)
}

func schemaHandler(c *gin.Context, _ *serviceHolder) {
	c.String(http.StatusOK, strings.TrimSpace(data.SchemaDefinition))
}

func healthHandler(c *gin.Context, holder *serviceHolder) {
	svc, _, err := holder.get(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, types.HealthResponse{
			Status: types.HealthStatusDown,
			Checks: []types.HealthChecks{{
				Name:   "Migrator",
				Status: types.HealthStatusDown,
				Data:   &types.HealthData{Details: err.Error()},
			}},
		})
		return
	}

	healthStatus := svc.HealthCheck(c.Request.Context())

	status := http.StatusOK
	if healthStatus.Status == types.HealthStatusDown {
		status = http.StatusServiceUnavailable
	}

	c.JSON(status, healthStatus)
}

// GraphQL endpoint
func serviceHandler(c *gin.Context, holder *serviceHolder) {
	var params struct {
		Query         string                 `json:"query"`
		OperationName string                 `json:"operationName"`
		Variables     map[string]interface{} `json:"variables"`
	}
	if err := c.ShouldBindJSON(&params); err != nil {
		common.LogError(c.Request.Context(), "Bad request: %v", err.Error())
		errorMsg := errorMessage{"Invalid request, please see documentation for valid JSON payload"}
		c.AbortWithStatusJSON(http.StatusBadRequest, errorResponse{Errors: []errorMessage{errorMsg}})
		return
	}

	_, schema, err := holder.get(c.Request.Context())
	if err != nil {
		common.LogError(c.Request.Context(), "Failed to initialize migrator service: %v", err.Error())
		c.AbortWithStatusJSON(http.StatusInternalServerError, errorResponse{Errors: []errorMessage{{Message: err.Error()}}})
		return
	}

	response := schema.Exec(c.Request.Context(), params.Query, params.OperationName, params.Variables)
	if response.Errors == nil {
		c.JSON(http.StatusOK, response)
	} else {
		c.JSON(http.StatusInternalServerError, response)
	}
}

func CreateRouterAndPrometheus(versionInfo *types.VersionInfo, config *config.Config, newService Factory) *gin.Engine {
	r, _ := CreateRouterAndPrometheusWithClose(versionInfo, config, newService)
	return r
}

// CreateRouterAndPrometheusWithClose builds the Gin router with Prometheus instrumentation
// and returns a close function that releases the lazily initialized migrator.Service.
func CreateRouterAndPrometheusWithClose(versionInfo *types.VersionInfo, config *config.Config, newService Factory) (*gin.Engine, func() error) {
	r := gin.New()

	p := ginprom.New(
		ginprom.Engine(r),
		ginprom.Namespace("migrator"),
		ginprom.Subsystem("gin"),
		ginprom.Path("/metrics"),
	)
	p.AddCustomGauge("info", "Information about migrator app", []string{"version"})
	p.AddCustomGauge("versions_created", "Number of versions created by migrator", []string{})
	p.AddCustomGauge("tenants_created", "Number of migrations applied by migrator", []string{})
	p.AddCustomGauge("migrations_applied", "Number of migrations applied by migrator", []string{"type"})
	p.AddCustomGauge("pending_migrations", "Number of pending non-script migrations across all schemas", []string{})
	p.AddCustomGauge("tenants_out_of_date", "Number of tenants with pending migrations, checksum mismatches, or unresolved failures", []string{})
	p.AddCustomGauge("tenants_failed", "Number of tenants with unresolved migration failures", []string{})

	p.SetGaugeValue("info", []string{versionInfo.Release + " @ " + versionInfo.Sha}, 1)
	p.SetGaugeValue("pending_migrations", []string{}, 0)
	p.SetGaugeValue("tenants_out_of_date", []string{}, 0)
	p.SetGaugeValue("tenants_failed", []string{}, 0)

	r.Use(p.Instrument())

	metrics := metrics.New(p)

	return SetupRouterWithClose(r, versionInfo, config, metrics, newService)
}

// SetupRouter setups router
func SetupRouter(r *gin.Engine, versionInfo *types.VersionInfo, config *config.Config, metrics metrics.Metrics, newService Factory) *gin.Engine {
	router, _ := SetupRouterWithClose(r, versionInfo, config, metrics, newService)
	return router
}

// SetupRouterWithClose sets up the router and returns a close function for the underlying migrator.Service.
func SetupRouterWithClose(r *gin.Engine, versionInfo *types.VersionInfo, config *config.Config, metrics metrics.Metrics, newService Factory) (*gin.Engine, func() error) {
	r.HandleMethodNotAllowed = true
	r.Use(logLevelHandler(config), recovery(), requestIDHandler(), requestLoggerHandler(), deprecationHeaderHandler(config))

	if strings.TrimSpace(config.PathPrefix) == "" {
		config.PathPrefix = "/"
	}

	holder := &serviceHolder{
		config:     config,
		metrics:    metrics,
		newService: newService,
	}

	r.GET(config.PathPrefix+"/", func(c *gin.Context) {
		c.JSON(http.StatusOK, versionInfo)
	})

	r.GET(config.PathPrefix+"/health", makeHandler(holder, healthHandler))

	v1 := r.Group(config.PathPrefix + "/v1")
	v1.Any("/*any", func(c *gin.Context) {
		c.Status(http.StatusGone)
	})

	v2 := r.Group(config.PathPrefix + "/v2")
	v2.GET("/config", makeHandler(holder, configHandler))
	v2.GET("/schema", makeHandler(holder, schemaHandler))
	v2.POST("/service", makeHandler(holder, serviceHandler))

	return r, holder.close
}
