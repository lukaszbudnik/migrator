package config

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"

	"gopkg.in/go-playground/validator.v9"
	"gopkg.in/yaml.v3"
)

const (
	// DefaultLockTimeout is the default maximum duration to wait when acquiring a database lock
	DefaultLockTimeout = 30 * time.Second

	// TransactionModeVersion executes an entire version in a single transaction (default for PostgreSQL and MSSQL)
	TransactionModeVersion = "version"
	// TransactionModeTenant executes all planned migrations for each schema in its own transaction
	TransactionModeTenant = "tenant"
	// TransactionModeMigration executes each individual migration file per schema in its own transaction (default for MySQL and MongoDB)
	TransactionModeMigration = "migration"

	// OnTenantFailureStop halts the rollout on the first failing schema/migration (default)
	OnTenantFailureStop = "stop"
	// OnTenantFailureContinue isolates failing schemas and continues applying migrations to remaining healthy tenants
	OnTenantFailureContinue = "continue"
)

// Config represents Migrator's yaml configuration file
type Config struct {
	BaseLocation      string   `yaml:"baseLocation" validate:"required"`
	Driver            string   `yaml:"driver" validate:"required"`
	DataSource        string   `yaml:"dataSource" validate:"required"`
	TenantSelect      string   `yaml:"tenantSelect,omitempty"`
	TenantInsert      string   `yaml:"tenantInsert,omitempty"`
	TenantSelectSQL   string   `yaml:"tenantSelectSQL,omitempty"` // Deprecated: use TenantSelect instead
	TenantInsertSQL   string   `yaml:"tenantInsertSQL,omitempty"` // Deprecated: use TenantInsert instead
	SchemaPlaceHolder string   `yaml:"schemaPlaceHolder,omitempty"`
	SingleMigrations  []string `yaml:"singleMigrations" validate:"min=1"`
	TenantMigrations  []string `yaml:"tenantMigrations,omitempty"`
	SingleScripts     []string `yaml:"singleScripts,omitempty"`
	TenantScripts     []string `yaml:"tenantScripts,omitempty"`
	Port              string   `yaml:"port,omitempty"`
	PathPrefix        string   `yaml:"pathPrefix,omitempty"`
	WebHookURL        string   `yaml:"webHookURL,omitempty"`
	WebHookHeaders    []string `yaml:"webHookHeaders,omitempty"`
	WebHookTemplate   string   `yaml:"webHookTemplate,omitempty"`
	LogLevel          string   `yaml:"logLevel,omitempty" validate:"logLevel"`
	LockTimeout       string   `yaml:"lockTimeout,omitempty" validate:"lockTimeout"`
	ValidateCheckSums *bool    `yaml:"validateCheckSums,omitempty"`
	TransactionMode   string   `yaml:"transactionMode,omitempty" validate:"transactionMode"`
	OnTenantFailure   string   `yaml:"onTenantFailure,omitempty" validate:"onTenantFailure"`
	TenantConcurrency int      `yaml:"tenantConcurrency,omitempty" validate:"gte=0"`
}

// GetTransactionMode returns the effective transaction mode (explicit config value, or driver-appropriate default:
// "migration" for MySQL/MongoDB where DDL cannot be rolled back atomically across statements, "version" for PostgreSQL/MSSQL).
func (c *Config) GetTransactionMode() string {
	if c != nil {
		if m := strings.ToLower(strings.TrimSpace(c.TransactionMode)); m != "" {
			return m
		}
		if c.Driver == "mysql" || c.Driver == "mongodb" {
			return TransactionModeMigration
		}
	}
	return TransactionModeVersion
}

// GetOnTenantFailure returns the configured tenant failure policy ("stop" or "continue"), defaulting to "stop".
func (c *Config) GetOnTenantFailure() string {
	if c != nil {
		if p := strings.ToLower(strings.TrimSpace(c.OnTenantFailure)); p != "" {
			return p
		}
	}
	return OnTenantFailureStop
}

// GetTenantConcurrency returns the maximum number of tenant schemas migrated in parallel (defaults to 1 = sequential).
func (c *Config) GetTenantConcurrency() int {
	if c != nil && c.TenantConcurrency > 0 {
		return c.TenantConcurrency
	}
	return 1
}

// ShouldValidateCheckSums returns true unless validateCheckSums is explicitly set to false
func (c *Config) ShouldValidateCheckSums() bool {
	if c == nil || c.ValidateCheckSums == nil {
		return true
	}
	return *c.ValidateCheckSums
}

// GetLockTimeout returns the configured lock timeout duration or DefaultLockTimeout if unset
func (c *Config) GetLockTimeout() time.Duration {
	if c == nil || strings.TrimSpace(c.LockTimeout) == "" {
		return DefaultLockTimeout
	}
	d, err := time.ParseDuration(strings.TrimSpace(c.LockTimeout))
	if err != nil || d <= 0 {
		return DefaultLockTimeout
	}
	return d
}

// GetTenantSelect returns tenant select query/statement with backward compatibility
func (c *Config) GetTenantSelect() string {
	// New field takes precedence
	if c.TenantSelect != "" {
		return c.TenantSelect
	}
	// Fall back to deprecated field with warning
	if c.TenantSelectSQL != "" {
		// Note: We can't use common.LogWarn here as it requires context
		// The warning will be logged when the config is actually used
		return c.TenantSelectSQL
	}
	return ""
}

// GetTenantInsert returns tenant insert query/statement with backward compatibility
func (c *Config) GetTenantInsert() string {
	// New field takes precedence
	if c.TenantInsert != "" {
		return c.TenantInsert
	}
	// Fall back to deprecated field with warning
	if c.TenantInsertSQL != "" {
		// Note: We can't use common.LogWarn here as it requires context
		// The warning will be logged when the config is actually used
		return c.TenantInsertSQL
	}
	return ""
}

// IsUsingDeprecatedTenantSelectSQL returns true if deprecated field is being used
func (c *Config) IsUsingDeprecatedTenantSelectSQL() bool {
	return c.TenantSelect == "" && c.TenantSelectSQL != ""
}

// IsUsingDeprecatedTenantInsertSQL returns true if deprecated field is being used
func (c *Config) IsUsingDeprecatedTenantInsertSQL() bool {
	return c.TenantInsert == "" && c.TenantInsertSQL != ""
}

func (config Config) String() string {
	c, _ := yaml.Marshal(config)
	return strings.TrimSpace(string(c))
}

// FromFile reads config from file which name is passed as an argument
func FromFile(configFileName string) (*Config, error) {
	contents, err := os.ReadFile(configFileName)

	if err != nil {
		return nil, err
	}

	return FromBytes(contents)
}

// Validate validates config fields after YAML loading and environment variable substitution.
func (c *Config) Validate() error {
	if c == nil {
		return fmt.Errorf("config must not be nil")
	}
	if strings.TrimSpace(c.BaseLocation) == "" {
		return fmt.Errorf("baseLocation is required")
	}
	if strings.TrimSpace(c.Driver) == "" {
		return fmt.Errorf("driver is required")
	}
	if strings.TrimSpace(c.DataSource) == "" {
		return fmt.Errorf("dataSource is required")
	}
	if len(c.SingleMigrations) == 0 {
		return fmt.Errorf("singleMigrations must contain at least one directory")
	}
	if c.LogLevel != "" && c.LogLevel != "DEBUG" && c.LogLevel != "INFO" && c.LogLevel != "ERROR" && c.LogLevel != "PANIC" {
		return fmt.Errorf("invalid logLevel %q", c.LogLevel)
	}
	if strings.TrimSpace(c.LockTimeout) != "" {
		if d, err := time.ParseDuration(strings.TrimSpace(c.LockTimeout)); err != nil || d <= 0 {
			return fmt.Errorf("invalid lockTimeout %q: must be a positive duration (e.g. 30s, 1m)", c.LockTimeout)
		}
	}
	if m := strings.ToLower(strings.TrimSpace(c.TransactionMode)); m != "" &&
		m != TransactionModeVersion && m != TransactionModeTenant && m != TransactionModeMigration {
		return fmt.Errorf("invalid transactionMode %q: must be one of version, tenant, migration", c.TransactionMode)
	}
	if p := strings.ToLower(strings.TrimSpace(c.OnTenantFailure)); p != "" &&
		p != OnTenantFailureStop && p != OnTenantFailureContinue {
		return fmt.Errorf("invalid onTenantFailure %q: must be one of stop, continue", c.OnTenantFailure)
	}
	if c.TenantConcurrency < 0 {
		return fmt.Errorf("tenantConcurrency must be >= 0")
	}
	return nil
}

// FromBytes reads config from raw bytes passed as an argument
func FromBytes(contents []byte) (*Config, error) {
	var config Config

	if err := yaml.Unmarshal(contents, &config); err != nil {
		return nil, err
	}

	validate := validator.New()
	validate.RegisterValidation("logLevel", validateLogLevel)
	validate.RegisterValidation("lockTimeout", validateLockTimeout)
	validate.RegisterValidation("transactionMode", validateTransactionMode)
	validate.RegisterValidation("onTenantFailure", validateOnTenantFailure)
	if err := validate.Struct(config); err != nil {
		return nil, err
	}

	substituteEnvVariables(&config)

	if err := config.Validate(); err != nil {
		return nil, err
	}

	return &config, nil
}

func substituteEnvVariables(config *Config) {
	val := reflect.ValueOf(config).Elem()
	for i := 0; i < val.NumField(); i++ {
		valueField := val.Field(i)
		typeField := val.Type().Field(i)
		if val.CanAddr() && val.CanSet() {
			switch typeField.Type.Kind() {
			case reflect.String:
				s := valueField.Interface().(string)
				s = substituteEnvVariable(s)
				valueField.SetString(s)
			case reflect.Slice:
				ss := valueField.Interface().([]string)
				for i := range ss {
					ss[i] = substituteEnvVariable(ss[i])
				}
				valueField.Set(reflect.ValueOf(ss))
			}
		}
	}
}

func substituteEnvVariable(s string) string {
	start := strings.Index(s, "${")
	end := strings.Index(s, "}")
	if start > -1 && end > start && len(s) > end {
		after := s[0:start] + os.Getenv(s[start+2:end]) + s[end+1:]
		return substituteEnvVariable(after)
	}
	return s
}

func validateLogLevel(fl validator.FieldLevel) bool {
	value := fl.Field().String()
	return value == "" || value == "DEBUG" || value == "INFO" || value == "ERROR" || value == "PANIC"
}

func validateLockTimeout(fl validator.FieldLevel) bool {
	value := strings.TrimSpace(fl.Field().String())
	if value == "" {
		return true
	}
	if strings.Contains(value, "${") && strings.Contains(value, "}") {
		return true
	}
	d, err := time.ParseDuration(value)
	return err == nil && d > 0
}

func validateTransactionMode(fl validator.FieldLevel) bool {
	value := strings.ToLower(strings.TrimSpace(fl.Field().String()))
	if value == "" || (strings.Contains(value, "${") && strings.Contains(value, "}")) {
		return true
	}
	return value == TransactionModeVersion || value == TransactionModeTenant || value == TransactionModeMigration
}

func validateOnTenantFailure(fl validator.FieldLevel) bool {
	value := strings.ToLower(strings.TrimSpace(fl.Field().String()))
	if value == "" || (strings.Contains(value, "${") && strings.Contains(value, "}")) {
		return true
	}
	return value == OnTenantFailureStop || value == OnTenantFailureContinue
}
