package db

import (
	"testing"

	"github.com/lukaszbudnik/migrator/v2027/config"
	"github.com/lukaszbudnik/migrator/v2027/types"
	"github.com/stretchr/testify/assert"
)

func TestBaseDialectGetCreateTenantsTableSQL(t *testing.T) {
	config, err := config.FromFile("../test/migrator-postgresql.yaml")
	assert.Nil(t, err)

	dialect, err := newDialect(config)
	assert.Nil(t, err)

	createTenantsTableSQL := dialect.GetCreateTenantsTableSQL()

	expected := `
create table if not exists migrator.migrator_tenants (
  id serial primary key,
  name varchar(200) not null,
  created timestamp default now()
)
`

	assert.Equal(t, expected, createTenantsTableSQL)
}

func TestBaseDialectGetCreateMigrationsTableSQL(t *testing.T) {
	config, err := config.FromFile("../test/migrator-postgresql.yaml")
	assert.Nil(t, err)

	dialect, err := newDialect(config)
	assert.Nil(t, err)

	createMigrationsTableSQL := dialect.GetCreateMigrationsTableSQL()

	expected := `
create table if not exists migrator.migrator_migrations (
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

	assert.Equal(t, expected, createMigrationsTableSQL)
}

func TestBaseDialectGetCreateSchemaSQL(t *testing.T) {
	config, err := config.FromFile("../test/migrator-postgresql.yaml")
	assert.Nil(t, err)

	dialect, err := newDialect(config)
	assert.Nil(t, err)

	createSchemaSQL, err := dialect.GetCreateSchemaSQL("abc")
	assert.Nil(t, err)

	expected := "create schema if not exists abc"

	assert.Equal(t, expected, createSchemaSQL)
}

func TestBaseDialectGetCreateSchemaSQLError(t *testing.T) {
	config, err := config.FromFile("../test/migrator-postgresql.yaml")
	assert.Nil(t, err)

	dialect, err := newDialect(config)
	assert.Nil(t, err)

	sqlInjection := "abc; drop schema migrator;"
	_, err = dialect.GetCreateSchemaSQL(sqlInjection)
	assert.ErrorIs(t, err, types.ErrInvalidSchemaName)
	assert.Contains(t, err.Error(), sqlInjection)
}

func TestBaseDialectGetVersionsSelectSQL(t *testing.T) {
	config, err := config.FromFile("../test/migrator-postgresql.yaml")
	assert.Nil(t, err)

	dialect, err := newDialect(config)
	assert.Nil(t, err)

	versionsSelectSQL := dialect.GetVersionsSelectSQL()

	expected := "select mv.id as vid, mv.name as vname, mv.status as vstatus, mv.created as vcreated, mm.id as mid, mm.name, mm.source_dir, mm.filename, mm.type, mm.db_schema, mm.created, mm.contents, mm.checksum, mm.status as mstatus, mm.error from migrator.migrator_versions mv left join migrator.migrator_migrations mm on mv.id = mm.version_id order by vid desc, mid asc"

	assert.Equal(t, expected, versionsSelectSQL)
}

func TestBaseDialectGetCheckInitTablesSQL(t *testing.T) {
	cfg := &config.Config{Driver: "postgres"}
	d, err := newDialect(cfg)
	assert.Nil(t, err)

	assert.Equal(t,
		"select (select count(*) from information_schema.tables where table_schema = 'migrator' and table_name in ('migrator_migrations', 'migrator_versions', 'migrator_tenants')) + (select count(*) from information_schema.columns where table_schema = 'migrator' and ((table_name = 'migrator_versions' and column_name = 'status') or (table_name = 'migrator_migrations' and column_name in ('status', 'error'))))",
		d.GetCheckInitTablesSQL(true),
	)
	assert.Equal(t,
		"select (select count(*) from information_schema.tables where table_schema = 'migrator' and table_name in ('migrator_migrations', 'migrator_versions')) + (select count(*) from information_schema.columns where table_schema = 'migrator' and ((table_name = 'migrator_versions' and column_name = 'status') or (table_name = 'migrator_migrations' and column_name in ('status', 'error'))))",
		d.GetCheckInitTablesSQL(false),
	)
}
