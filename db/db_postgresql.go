package db

import (
	"context"
	"database/sql"
	"fmt"
	// blank import for PostgreSQL driver
	_ "github.com/jackc/pgx/v5/stdlib"
)

type postgreSQLDialect struct {
	baseDialect
}

const (
	insertMigrationPostgreSQLDialectSQL      = "insert into %v.%v (name, source_dir, filename, type, db_schema, contents, checksum, version_id, status, error) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)"
	insertTenantPostgreSQLDialectSQL         = "insert into %v.%v (name) values ($1)"
	insertVersionPostgreSQLDialectSQL        = "insert into %v.%v (name, status) values ($1, $2) returning id"
	updateVersionStatusPostgreSQLDialectSQL  = "update %v.%v set status = $1 where id = $2"
	selectVersionsByFilePostgreSQLDialectSQL = "select mv.id as vid, mv.name as vname, mv.status as vstatus, mv.created as vcreated, mm.id as mid, mm.name, mm.source_dir, mm.filename, mm.type, mm.db_schema, mm.created, mm.contents, mm.checksum, mm.status as mstatus, mm.error from %v.%v mv left join %v.%v mm on mv.id = mm.version_id where mv.id in (select version_id from %v.%v where filename = $1) order by vid desc, mid asc"
	selectVersionByIDPostgreSQLDialectSQL    = "select mv.id as vid, mv.name as vname, mv.status as vstatus, mv.created as vcreated, mm.id as mid, mm.name, mm.source_dir, mm.filename, mm.type, mm.db_schema, mm.created, mm.contents, mm.checksum, mm.status as mstatus, mm.error from %v.%v mv left join %v.%v mm on mv.id = mm.version_id where mv.id = $1 order by mid asc"
	selectMigrationByIDPostgreSQLDialectSQL  = "select id, version_id, name, source_dir, filename, type, db_schema, created, contents, checksum, status, error from %v.%v where id = $1"
	tryAcquireLockPostgreSQLDialectSQL       = "select pg_try_advisory_lock($1)"
	releaseLockPostgreSQLDialectSQL          = "select pg_advisory_unlock($1)"
	versionsTableSetupPostgreSQLDialectSQL   = `
do $$
begin
if not exists (select * from information_schema.tables where table_schema = '%v' and table_name = '%v') then
  create table %v.%v (
    id serial primary key,
    name varchar(200) not null,
    status varchar(20) not null default 'completed',
    created timestamp with time zone default now()
  );
  alter table %v.%v add column version_id integer;
  create index migrator_versions_version_id_idx on %v.%v (version_id);
  if exists (select * from %v.%v) then
    insert into %v.%v (name, status) values ('Initial version', 'completed');
    -- initial version_id sequence is always 1
    update %v.%v set version_id = 1;
  end if;
  alter table %v.%v
    alter column version_id set not null,
    add constraint migrator_versions_version_id_fk foreign key (version_id) references %v.%v (id) on delete cascade;
end if;
end $$;
`
	upgradeMetadataPostgreSQLDialectSQL = `
do $$
begin
  alter table %v.%v add column if not exists status varchar(20) not null default 'completed';
  alter table %v.%v add column if not exists status varchar(20) not null default 'applied';
  alter table %v.%v add column if not exists error text;
end $$;
`
)

// GetDriverName returns the database/sql driver name for PostgreSQL (pgx)
func (pd *postgreSQLDialect) GetDriverName() string {
	return "pgx"
}

// LastInsertIDSupported instructs migrator if Result.LastInsertId() is supported by the DB driver
func (pd *postgreSQLDialect) LastInsertIDSupported() bool {
	return false
}

// GetMigrationInsertSQL returns PostgreSQL-specific migration insert SQL statement
func (pd *postgreSQLDialect) GetMigrationInsertSQL() string {
	return fmt.Sprintf(insertMigrationPostgreSQLDialectSQL, migratorSchema, migratorMigrationsTable)
}

// GetTenantInsertSQL returns PostgreSQL-specific migrator's default tenant insert SQL statement
func (pd *postgreSQLDialect) GetTenantInsertSQL() string {
	return fmt.Sprintf(insertTenantPostgreSQLDialectSQL, migratorSchema, migratorTenantsTable)
}

func (pd *postgreSQLDialect) GetVersionInsertSQL() string {
	return fmt.Sprintf(insertVersionPostgreSQLDialectSQL, migratorSchema, migratorVersionsTable)
}

func (pd *postgreSQLDialect) GetVersionUpdateStatusSQL() string {
	return fmt.Sprintf(updateVersionStatusPostgreSQLDialectSQL, migratorSchema, migratorVersionsTable)
}

// GetCreateVersionsTableSQL returns PostgreSQL-specific SQL which does:
// 1. create versions table
// 2. alter statement used to add version column to migration
// 3. create initial version if migrations exists (backwards compatibility)
// 4. create not null consttraint on version column
func (pd *postgreSQLDialect) GetCreateVersionsTableSQL() []string {
	return []string{fmt.Sprintf(versionsTableSetupPostgreSQLDialectSQL, migratorSchema, migratorVersionsTable, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorVersionsTable)}
}

// GetUpgradeMetadataSQL idempotently adds status and error columns to existing migrator metadata tables.
func (pd *postgreSQLDialect) GetUpgradeMetadataSQL() []string {
	return []string{fmt.Sprintf(upgradeMetadataPostgreSQLDialectSQL, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable)}
}

func (pd *postgreSQLDialect) GetVersionsByFileSQL() string {
	return fmt.Sprintf(selectVersionsByFilePostgreSQLDialectSQL, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable)
}

func (pd *postgreSQLDialect) GetVersionByIDSQL() string {
	return fmt.Sprintf(selectVersionByIDPostgreSQLDialectSQL, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable)
}

func (pd *postgreSQLDialect) GetMigrationByIDSQL() string {
	return fmt.Sprintf(selectMigrationByIDPostgreSQLDialectSQL, migratorSchema, migratorMigrationsTable)
}

func (pd *postgreSQLDialect) TryAcquireLock(ctx context.Context, conn *sql.Conn) (bool, error) {
	var acquired bool
	if err := conn.QueryRowContext(ctx, tryAcquireLockPostgreSQLDialectSQL, migratorAdvisoryLockID).Scan(&acquired); err != nil {
		return false, err
	}
	return acquired, nil
}

func (pd *postgreSQLDialect) ReleaseLock(ctx context.Context, conn *sql.Conn) error {
	var released bool
	if err := conn.QueryRowContext(ctx, releaseLockPostgreSQLDialectSQL, migratorAdvisoryLockID).Scan(&released); err != nil {
		return err
	}
	if !released {
		return fmt.Errorf("PostgreSQL advisory lock %d was not held by this session", migratorAdvisoryLockID)
	}
	return nil
}
