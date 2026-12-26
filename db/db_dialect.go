package db

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"

	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/types"
)

var isValidIdentifier = regexp.MustCompile(`^[A-Za-z0-9_-]+$`).MatchString

// dialect returns SQL statements for given DB
type dialect interface {
	GetDriverName() string
	GetTenantInsertSQL() string
	GetTenantSelectSQL() string
	GetMigrationInsertSQL() string
	GetMigrationSelectSQL() string
	GetMigrationByIDSQL() string
	GetCreateTenantsTableSQL() string
	GetCreateMigrationsTableSQL() string
	GetCreateSchemaSQL(string) (string, error)
	GetCreateVersionsTableSQL() []string
	GetUpgradeMetadataSQL() []string
	GetCheckInitTablesSQL(includeTenants bool) string
	GetVersionInsertSQL() string
	GetVersionUpdateStatusSQL() string
	GetVersionsSelectSQL() string
	GetVersionsByFileSQL() string
	GetVersionByIDSQL() string
	LastInsertIDSupported() bool
	TryAcquireLock(ctx context.Context, conn *sql.Conn) (bool, error)
	ReleaseLock(ctx context.Context, conn *sql.Conn) error
}

// baseDialect struct is used to provide default dialect interface implementation
type baseDialect struct {
}

const (
	selectVersionsSQL        = "select mv.id as vid, mv.name as vname, mv.status as vstatus, mv.created as vcreated, mm.id as mid, mm.name, mm.source_dir, mm.filename, mm.type, mm.db_schema, mm.created, mm.contents, mm.checksum, mm.status as mstatus, mm.error from %v.%v mv left join %v.%v mm on mv.id = mm.version_id order by vid desc, mid asc"
	selectMigrationsSQL      = "select id, version_id, name, source_dir as sd, filename, type, db_schema, created, contents, checksum, status, error from %v.%v where status in ('applied', 'undone') order by name, source_dir, id asc"
	selectTenantsSQL         = "select name from %v.%v"
	createMigrationsTableSQL = `
create table if not exists %v.%v (
  id serial primary key,
  name varchar(200) not null,
  source_dir varchar(200) not null,
  filename varchar(200) not null,
  type int not null,
  db_schema varchar(200) not null,
  created timestamp default now(),
	contents text,
	checksum varchar(64),
	status varchar(20) not null default 'applied',
	error text
)
`
	createTenantsTableSQL = `
create table if not exists %v.%v (
  id serial primary key,
  name varchar(200) not null,
  created timestamp default now()
)
`
	createSchemaSQL = "create schema if not exists %v"
)

// GetCreateTenantsTableSQL returns migrator's default create tenants table SQL statement.
// This SQL is used by both MySQL and PostgreSQL.
func (bd *baseDialect) GetCreateTenantsTableSQL() string {
	return fmt.Sprintf(createTenantsTableSQL, migratorSchema, migratorTenantsTable)
}

// GetCreateMigrationsTableSQL returns migrator's create migrations table SQL statement.
// This SQL is used by both MySQL and PostgreSQL.
func (bd *baseDialect) GetCreateMigrationsTableSQL() string {
	return fmt.Sprintf(createMigrationsTableSQL, migratorSchema, migratorMigrationsTable)
}

// GetTenantSelectSQL returns migrator's default tenant select SQL statement.
// This SQL is used by all MySQL, PostgreSQL, and MS SQL.
func (bd *baseDialect) GetTenantSelectSQL() string {
	return fmt.Sprintf(selectTenantsSQL, migratorSchema, migratorTenantsTable)
}

// GetMigrationSelectSQL returns migrator's applied migrations select SQL statement.
// Failed migration rows are excluded so diffing, pending, and checksum checks only consider applied migrations.
// This SQL is used by all MySQL, PostgreSQL, MS SQL.
func (bd *baseDialect) GetMigrationSelectSQL() string {
	return fmt.Sprintf(selectMigrationsSQL, migratorSchema, migratorMigrationsTable)
}

// GetCreateSchemaSQL returns create schema SQL statement.
// This SQL is used by both MySQL and PostgreSQL.
func (bd *baseDialect) GetCreateSchemaSQL(schema string) (string, error) {
	if !isValidIdentifier(schema) {
		return "", fmt.Errorf("%w: %q", types.ErrInvalidSchemaName, schema)
	}
	return fmt.Sprintf(createSchemaSQL, schema), nil
}

// GetVersionsSelectSQL returns select SQL statement that returns all versions
// This SQL is used by both MySQL and PostgreSQL.
func (bd *baseDialect) GetVersionsSelectSQL() string {
	return fmt.Sprintf(selectVersionsSQL, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable)
}

// GetCheckInitTablesSQL returns a read-only SQL query counting how many required migrator metadata tables
// and Phase 1.5 status/error columns exist.
// This SQL is used by PostgreSQL, MySQL, and MS SQL.
func (bd *baseDialect) GetCheckInitTablesSQL(includeTenants bool) string {
	var tablesClause string
	if includeTenants {
		tablesClause = fmt.Sprintf("select count(*) from information_schema.tables where table_schema = '%v' and table_name in ('%v', '%v', '%v')", migratorSchema, migratorMigrationsTable, migratorVersionsTable, migratorTenantsTable)
	} else {
		tablesClause = fmt.Sprintf("select count(*) from information_schema.tables where table_schema = '%v' and table_name in ('%v', '%v')", migratorSchema, migratorMigrationsTable, migratorVersionsTable)
	}
	colsClause := fmt.Sprintf("select count(*) from information_schema.columns where table_schema = '%v' and ((table_name = '%v' and column_name = 'status') or (table_name = '%v' and column_name in ('status', 'error')))", migratorSchema, migratorVersionsTable, migratorMigrationsTable)
	return fmt.Sprintf("select (%s) + (%s)", tablesClause, colsClause)
}

// newDialect constructs dialect instance based on the passed Config
func newDialect(config *config.Config) (dialect, error) {

	var d dialect

	switch config.Driver {
	case "mysql":
		d = &mySQLDialect{}
	case "sqlserver":
		d = &msSQLDialect{}
	case "postgres", "pgx":
		// migrator switched to jackc/pgx PostgreSQL driver;
		// for backward compatibility the external Driver name is still "postgres" while dialect.GetDriverName() returns "pgx"
		d = &postgreSQLDialect{}
	default:
		return nil, fmt.Errorf("%w: %s", types.ErrUnsupportedDriver, config.Driver)
	}

	return d, nil
}
