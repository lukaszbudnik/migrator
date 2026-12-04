package db

import (
	"context"
	"database/sql"
	"fmt"
	// blank import for MySQL driver
	_ "github.com/go-sql-driver/mysql"
)

type mySQLDialect struct {
	baseDialect
}

const (
	insertMigrationMySQLDialectSQL             = "insert into %v.%v (name, source_dir, filename, type, db_schema, contents, checksum, version_id, status, error) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
	insertTenantMySQLDialectSQL                = "insert into %v.%v (name) values (?)"
	insertVersionMySQLDialectSQL               = "insert into %v.%v (name, status) values (?, ?)"
	updateVersionStatusMySQLDialectSQL         = "update %v.%v set status = ? where id = ?"
	selectVersionsByFileMySQLDialectSQL        = "select mv.id as vid, mv.name as vname, mv.status as vstatus, mv.created as vcreated, mm.id as mid, mm.name, mm.source_dir, mm.filename, mm.type, mm.db_schema, mm.created, mm.contents, mm.checksum, mm.status as mstatus, mm.error from %v.%v mv left join %v.%v mm on mv.id = mm.version_id where mv.id in (select version_id from %v.%v where filename = ?) order by vid desc, mid asc"
	selectVersionByIDMySQLDialectSQL           = "select mv.id as vid, mv.name as vname, mv.status as vstatus, mv.created as vcreated, mm.id as mid, mm.name, mm.source_dir, mm.filename, mm.type, mm.db_schema, mm.created, mm.contents, mm.checksum, mm.status as mstatus, mm.error from %v.%v mv left join %v.%v mm on mv.id = mm.version_id where mv.id = ? order by mid asc"
	selectMigrationByIDMySQLDialectSQL         = "select id, version_id, name, source_dir, filename, type, db_schema, created, contents, checksum, status, error from %v.%v where id = ?"
	tryAcquireLockMySQLDialectSQL              = "select get_lock(?, 0)"
	releaseLockMySQLDialectSQL                 = "select release_lock(?)"
	versionsTableSetupMySQLDropDialectSQL      = `drop procedure if exists migrator_create_versions`
	versionsTableSetupMySQLCallDialectSQL      = `call migrator_create_versions()`
	versionsTableSetupMySQLProcedureDialectSQL = `
create procedure migrator_create_versions()
begin
if not exists (select * from information_schema.tables where table_schema = '%v' and table_name = '%v') then
  create table %v.%v (
    id serial primary key,
    name varchar(200) not null,
    status varchar(20) not null default 'completed',
    created timestamp default now()
  );
  alter table %v.%v add column version_id bigint unsigned;
  create index migrator_versions_version_id_idx on %v.%v (version_id);
  if exists (select * from %v.%v) then
    insert into %v.%v (name, status) values ('Initial version', 'completed');
    -- initial version_id sequence is always 1
    update %v.%v set version_id = 1;
  end if;
  alter table %v.%v
    modify version_id bigint unsigned not null;
  alter table %v.%v
    add constraint migrator_versions_version_id_fk foreign key (version_id) references %v.%v (id) on delete cascade;
end if;
end;
`
	upgradeMetadataMySQLDropDialectSQL      = `drop procedure if exists migrator_upgrade_metadata`
	upgradeMetadataMySQLCallDialectSQL      = `call migrator_upgrade_metadata()`
	upgradeMetadataMySQLProcedureDialectSQL = `
create procedure migrator_upgrade_metadata()
begin
if not exists (select 1 from information_schema.columns where table_schema = '%v' and table_name = '%v' and column_name = 'status') then
  alter table %v.%v add column status varchar(20) not null default 'completed';
end if;
if not exists (select 1 from information_schema.columns where table_schema = '%v' and table_name = '%v' and column_name = 'status') then
  alter table %v.%v add column status varchar(20) not null default 'applied';
end if;
if not exists (select 1 from information_schema.columns where table_schema = '%v' and table_name = '%v' and column_name = 'error') then
  alter table %v.%v add column error text;
end if;
end;
`
)

// GetDriverName returns the database/sql driver name for MySQL
func (md *mySQLDialect) GetDriverName() string {
	return "mysql"
}

// LastInsertIDSupported instructs migrator if Result.LastInsertId() is supported by the DB driver
func (md *mySQLDialect) LastInsertIDSupported() bool {
	return true
}

// GetMigrationInsertSQL returns MySQL-specific migration insert SQL statement
func (md *mySQLDialect) GetMigrationInsertSQL() string {
	return fmt.Sprintf(insertMigrationMySQLDialectSQL, migratorSchema, migratorMigrationsTable)
}

// GetTenantInsertSQL returns MySQL-specific migrator's default tenant insert SQL statement
func (md *mySQLDialect) GetTenantInsertSQL() string {
	return fmt.Sprintf(insertTenantMySQLDialectSQL, migratorSchema, migratorTenantsTable)
}

func (md *mySQLDialect) GetVersionInsertSQL() string {
	return fmt.Sprintf(insertVersionMySQLDialectSQL, migratorSchema, migratorVersionsTable)
}

func (md *mySQLDialect) GetVersionUpdateStatusSQL() string {
	return fmt.Sprintf(updateVersionStatusMySQLDialectSQL, migratorSchema, migratorVersionsTable)
}

// GetCreateVersionsTableSQL returns MySQL-specific SQLs which does:
// 1. drop procedure if exists
// 2. create procedure
// 3. calls procedure
// far from ideal MySQL in contrast to MS SQL and PostgreSQL does not support the execution of anonymous blocks of code
func (md *mySQLDialect) GetCreateVersionsTableSQL() []string {
	return []string{
		versionsTableSetupMySQLDropDialectSQL,
		fmt.Sprintf(versionsTableSetupMySQLProcedureDialectSQL, migratorSchema, migratorVersionsTable, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorVersionsTable),
		versionsTableSetupMySQLCallDialectSQL,
	}
}

// GetUpgradeMetadataSQL idempotently adds status and error columns to existing MySQL migrator metadata tables.
func (md *mySQLDialect) GetUpgradeMetadataSQL() []string {
	return []string{
		upgradeMetadataMySQLDropDialectSQL,
		fmt.Sprintf(upgradeMetadataMySQLProcedureDialectSQL, migratorSchema, migratorVersionsTable, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable),
		upgradeMetadataMySQLCallDialectSQL,
	}
}

func (md *mySQLDialect) GetVersionsByFileSQL() string {
	return fmt.Sprintf(selectVersionsByFileMySQLDialectSQL, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable, migratorSchema, migratorMigrationsTable)
}

func (md *mySQLDialect) GetVersionByIDSQL() string {
	return fmt.Sprintf(selectVersionByIDMySQLDialectSQL, migratorSchema, migratorVersionsTable, migratorSchema, migratorMigrationsTable)
}

func (md *mySQLDialect) GetMigrationByIDSQL() string {
	return fmt.Sprintf(selectMigrationByIDMySQLDialectSQL, migratorSchema, migratorMigrationsTable)
}

func (md *mySQLDialect) TryAcquireLock(ctx context.Context, conn *sql.Conn) (bool, error) {
	var result sql.NullInt64
	if err := conn.QueryRowContext(ctx, tryAcquireLockMySQLDialectSQL, migratorLockName).Scan(&result); err != nil {
		return false, err
	}
	if !result.Valid {
		return false, fmt.Errorf("MySQL GET_LOCK returned NULL")
	}
	return result.Int64 == 1, nil
}

func (md *mySQLDialect) ReleaseLock(ctx context.Context, conn *sql.Conn) error {
	var result sql.NullInt64
	if err := conn.QueryRowContext(ctx, releaseLockMySQLDialectSQL, migratorLockName).Scan(&result); err != nil {
		return err
	}
	if !result.Valid {
		return fmt.Errorf("MySQL lock %q does not exist", migratorLockName)
	}
	if result.Int64 != 1 {
		return fmt.Errorf("MySQL lock %q was not held by this session", migratorLockName)
	}
	return nil
}
