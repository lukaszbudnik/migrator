package config

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"gopkg.in/go-playground/validator.v9"
	"gopkg.in/yaml.v3"
)

func TestFromFile(t *testing.T) {
	config, err := FromFile("../test/migrator-test.yaml")
	assert.Nil(t, err)
	assert.Equal(t, "test/migrations", config.BaseLocation)
	assert.Equal(t, "select name from migrator.migrator_tenants", config.TenantSelectSQL)
	assert.Equal(t, "postgres", config.Driver)
	assert.Equal(t, "user=postgres dbname=migrator_test host=192.168.99.100 port=55432 sslmode=disable", config.DataSource)
	assert.Equal(t, []string{"tenants"}, config.TenantMigrations)
	assert.Equal(t, []string{"public", "ref", "config"}, config.SingleMigrations)
	assert.Equal(t, "8811", config.Port)
	assert.Equal(t, "{schema}", config.SchemaPlaceHolder)
	assert.Equal(t, "https://slack.com/api/api.test", config.WebHookURL)
	assert.Equal(t, []string{"Authorization: Basic QWxhZGRpbjpPcGVuU2VzYW1l", "Content-Type: application/json", "X-CustomHeader: value1,value2"}, config.WebHookHeaders)
}

func TestWithEnvFromFile(t *testing.T) {
	os.Setenv("COMMIT_SHA", "62fd74506651982fe317721d7e07145f8c2fa166")
	config, err := FromFile("../test/migrator-test-envs.yaml")
	assert.Nil(t, err)
	assert.Equal(t, "s3://bucket-name/application-x/"+os.Getenv("TERM")+"/"+os.Getenv("COMMIT_SHA"), config.BaseLocation)
	assert.Equal(t, os.Getenv("PATH"), config.TenantSelectSQL)
	assert.Equal(t, os.Getenv("GOPATH"), config.TenantInsertSQL)
	assert.Equal(t, os.Getenv("PWD"), config.Driver)
	assert.Equal(t, fmt.Sprintf("lets_assume_password=%v&and_something_else=%v&param=value", os.Getenv("HOME"), os.Getenv("USER")), config.DataSource)
	assert.Equal(t, os.Getenv("_"), config.Port)
	assert.Equal(t, os.Getenv("USER"), config.SchemaPlaceHolder)
	assert.Equal(t, []string{"tenants"}, config.TenantMigrations)
	assert.Equal(t, []string{"public", "ref", "config"}, config.SingleMigrations)
	assert.Equal(t, os.Getenv("SHLVL"), config.WebHookURL)
	assert.Equal(t, fmt.Sprintf("X-Security-Token: %v", os.Getenv("USER")), config.WebHookHeaders[0])
}

func TestConfigString(t *testing.T) {
	config := &Config{
		BaseLocation:      "/opt/app/migrations",
		Driver:            "postgres",
		DataSource:        "user=p dbname=db host=localhost",
		TenantSelectSQL:   "select abc",
		TenantInsertSQL:   "insert into table",
		SchemaPlaceHolder: ":tenant",
		SingleMigrations:  []string{"ref"},
		TenantMigrations:  []string{"tenants"},
		SingleScripts:     []string{"procedures"},
		TenantScripts:     []string{},
		Port:              "8181",
		PathPrefix:        "",
		WebHookURL:        "https://hooks.slack.com/services/TTT/BBB/XXX",
		WebHookHeaders:    []string{},
		WebHookTemplate:   `{"text": "Results are: ${summary}"}`,
	}
	// check if go naming convention applies
	expected := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
tenantSelectSQL: select abc
tenantInsertSQL: insert into table
schemaPlaceHolder: :tenant
singleMigrations:
    - ref
tenantMigrations:
    - tenants
singleScripts:
    - procedures
port: "8181"
webHookURL: https://hooks.slack.com/services/TTT/BBB/XXX
webHookTemplate: '{"text": "Results are: ${summary}"}'`
	actual := fmt.Sprintf("%v", config)
	assert.Equal(t, expected, actual)
}

func TestConfigReadFromEmptyFileError(t *testing.T) {
	config, err := FromFile("../test/empty.yaml")
	assert.Nil(t, config)
	assert.IsType(t, (validator.ValidationErrors)(nil), err, "Should error because of validation errors")
}

func TestConfigReadFromNonExistingFileError(t *testing.T) {
	config, err := FromFile("abcxyz.yaml")
	assert.Nil(t, config)
	assert.IsType(t, (*os.PathError)(nil), err, "Should error because non-existing file")
}

func TestConfigFromWrongSyntaxFile(t *testing.T) {
	config, err := FromFile("../Dockerfile")
	assert.Nil(t, config)
	assert.IsType(t, (*yaml.TypeError)(nil), err, "Should error because of wrong yaml syntax")
}

func TestCustomValidatorLogLevelError(t *testing.T) {
	config := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
tenantSelectSQL: select abc
tenantInsertSQL: insert into table
schemaPlaceHolder: :tenant
singleMigrations:
    - ref
tenantMigrations:
    - tenants
singleScripts:
    - procedures
port: "8181"
webHookURL: https://hooks.slack.com/services/TTT/BBB/XXX
webHookTemplate: '{"text": "Results are: ${summary}"}'
logLevel: ABC`

	_, err := FromBytes([]byte(config))
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), `Error:Field validation for 'LogLevel' failed on the 'logLevel' tag`)
}

func TestGetLockTimeoutDefault(t *testing.T) {
	var nilCfg *Config
	assert.Equal(t, DefaultLockTimeout, nilCfg.GetLockTimeout())

	emptyCfg := &Config{}
	assert.Equal(t, DefaultLockTimeout, emptyCfg.GetLockTimeout())

	invalidCfg := &Config{LockTimeout: "invalid"}
	assert.Equal(t, DefaultLockTimeout, invalidCfg.GetLockTimeout())

	nonPositiveCfg := &Config{LockTimeout: "-5s"}
	assert.Equal(t, DefaultLockTimeout, nonPositiveCfg.GetLockTimeout())
}

func TestGetLockTimeoutCustom(t *testing.T) {
	raw := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref
lockTimeout: 45s`

	cfg, err := FromBytes([]byte(raw))
	assert.Nil(t, err)
	assert.Equal(t, "45s", cfg.LockTimeout)
	assert.Equal(t, 45*time.Second, cfg.GetLockTimeout())
}

func TestCustomValidatorLockTimeoutError(t *testing.T) {
	for _, bad := range []string{"abc", "30", "0s", "-10s"} {
		t.Run(bad, func(t *testing.T) {
			raw := fmt.Sprintf(`baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref
lockTimeout: %s`, bad)

			_, err := FromBytes([]byte(raw))
			assert.NotNil(t, err)
			assert.Contains(t, err.Error(), `Error:Field validation for 'LockTimeout' failed on the 'lockTimeout' tag`)
		})
	}
}

func TestLockTimeoutEnvSubstitution(t *testing.T) {
	raw := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref
lockTimeout: ${TEST_MIGRATOR_LOCK_TIMEOUT}`

	t.Setenv("TEST_MIGRATOR_LOCK_TIMEOUT", "15s")
	cfg, err := FromBytes([]byte(raw))
	assert.Nil(t, err)
	assert.Equal(t, 15*time.Second, cfg.GetLockTimeout())

	t.Setenv("TEST_MIGRATOR_LOCK_TIMEOUT", "")
	cfg, err = FromBytes([]byte(raw))
	assert.Nil(t, err)
	assert.Equal(t, DefaultLockTimeout, cfg.GetLockTimeout())

	t.Setenv("TEST_MIGRATOR_LOCK_TIMEOUT", "not-a-duration")
	_, err = FromBytes([]byte(raw))
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "invalid lockTimeout")
}

func TestShouldValidateCheckSumsDefaultTrue(t *testing.T) {
	var nilCfg *Config
	assert.True(t, nilCfg.ShouldValidateCheckSums())

	emptyCfg := &Config{}
	assert.True(t, emptyCfg.ShouldValidateCheckSums())

	raw := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref`

	cfg, err := FromBytes([]byte(raw))
	assert.Nil(t, err)
	assert.Nil(t, cfg.ValidateCheckSums)
	assert.True(t, cfg.ShouldValidateCheckSums())
}

func TestShouldValidateCheckSumsExplicitValues(t *testing.T) {
	rawFalse := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref
validateCheckSums: false`

	cfg, err := FromBytes([]byte(rawFalse))
	assert.Nil(t, err)
	assert.NotNil(t, cfg.ValidateCheckSums)
	assert.False(t, cfg.ShouldValidateCheckSums())

	rawTrue := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref
validateCheckSums: true`

	cfg, err = FromBytes([]byte(rawTrue))
	assert.Nil(t, err)
	assert.NotNil(t, cfg.ValidateCheckSums)
	assert.True(t, cfg.ShouldValidateCheckSums())
}

func TestGetTransactionModeDefaultsAndOverrides(t *testing.T) {
	var nilCfg *Config
	assert.Equal(t, TransactionModeVersion, nilCfg.GetTransactionMode())

	assert.Equal(t, TransactionModeVersion, (&Config{Driver: "postgres"}).GetTransactionMode())
	assert.Equal(t, TransactionModeVersion, (&Config{Driver: "pgx"}).GetTransactionMode())
	assert.Equal(t, TransactionModeVersion, (&Config{Driver: "sqlserver"}).GetTransactionMode())
	assert.Equal(t, TransactionModeMigration, (&Config{Driver: "mysql"}).GetTransactionMode())
	assert.Equal(t, TransactionModeMigration, (&Config{Driver: "mongodb"}).GetTransactionMode())

	// Explicit escape hatch overrides driver default
	assert.Equal(t, TransactionModeVersion, (&Config{Driver: "mysql", TransactionMode: "version"}).GetTransactionMode())
	assert.Equal(t, TransactionModeTenant, (&Config{Driver: "postgres", TransactionMode: "TENANT"}).GetTransactionMode())
	assert.Equal(t, TransactionModeMigration, (&Config{Driver: "sqlserver", TransactionMode: "migration"}).GetTransactionMode())

	raw := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref
transactionMode: tenant
onTenantFailure: continue
tenantConcurrency: 4`

	cfg, err := FromBytes([]byte(raw))
	assert.Nil(t, err)
	assert.Equal(t, TransactionModeTenant, cfg.GetTransactionMode())
	assert.Equal(t, OnTenantFailureContinue, cfg.GetOnTenantFailure())
	assert.Equal(t, 4, cfg.GetTenantConcurrency())
}

func TestTransactionModeAndOnTenantFailureValidationErrors(t *testing.T) {
	badTx := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref
transactionMode: invalid_mode`
	_, err := FromBytes([]byte(badTx))
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "TransactionMode")

	badPolicy := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref
onTenantFailure: skip`
	_, err = FromBytes([]byte(badPolicy))
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "OnTenantFailure")

	badConc := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref
tenantConcurrency: -2`
	_, err = FromBytes([]byte(badConc))
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "TenantConcurrency")
}

func TestTransactionModeAndOnTenantFailureEnvSubstitution(t *testing.T) {
	raw := `baseLocation: /opt/app/migrations
driver: postgres
dataSource: user=p dbname=db host=localhost
singleMigrations:
    - ref
transactionMode: ${TEST_MIGRATOR_TX_MODE}
onTenantFailure: ${TEST_MIGRATOR_ON_FAILURE}`

	t.Setenv("TEST_MIGRATOR_TX_MODE", "tenant")
	t.Setenv("TEST_MIGRATOR_ON_FAILURE", "continue")
	cfg, err := FromBytes([]byte(raw))
	assert.Nil(t, err)
	assert.Equal(t, TransactionModeTenant, cfg.GetTransactionMode())
	assert.Equal(t, OnTenantFailureContinue, cfg.GetOnTenantFailure())

	t.Setenv("TEST_MIGRATOR_TX_MODE", "bogus")
	_, err = FromBytes([]byte(raw))
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "invalid transactionMode")

	t.Setenv("TEST_MIGRATOR_TX_MODE", "tenant")
	t.Setenv("TEST_MIGRATOR_ON_FAILURE", "bogus")
	_, err = FromBytes([]byte(raw))
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), "invalid onTenantFailure")
}

func TestOnTenantFailureAndTenantConcurrencyDefaults(t *testing.T) {
	var nilCfg *Config
	assert.Equal(t, OnTenantFailureStop, nilCfg.GetOnTenantFailure())
	assert.Equal(t, 1, nilCfg.GetTenantConcurrency())

	emptyCfg := &Config{}
	assert.Equal(t, OnTenantFailureStop, emptyCfg.GetOnTenantFailure())
	assert.Equal(t, 1, emptyCfg.GetTenantConcurrency())
}
