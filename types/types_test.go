package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMigrationTypeStringAndUnmarshalGraphQL(t *testing.T) {
	assert.Equal(t, "SingleMigration", MigrationTypeSingleMigration.String())
	assert.Equal(t, "TenantMigration", MigrationTypeTenantMigration.String())
	assert.Equal(t, "SingleScript", MigrationTypeSingleScript.String())
	assert.Equal(t, "TenantScript", MigrationTypeTenantScript.String())
	assert.Equal(t, "Unknown(99)", MigrationType(99).String())

	var mt MigrationType
	assert.NoError(t, mt.UnmarshalGraphQL("TenantMigration"))
	assert.Equal(t, MigrationTypeTenantMigration, mt)

	err := mt.UnmarshalGraphQL("InvalidType")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unknown MigrationType literal")

	err = mt.UnmarshalGraphQL(123)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "wrong type for MigrationType")
}

func TestActionStringAndUnmarshalGraphQL(t *testing.T) {
	assert.Equal(t, "Apply", ActionApply.String())
	assert.Equal(t, "Sync", ActionSync.String())
	assert.Equal(t, "Repair", ActionRepair.String())
	assert.Equal(t, "Unknown(99)", Action(99).String())

	var a Action
	assert.NoError(t, a.UnmarshalGraphQL("Repair"))
	assert.Equal(t, ActionRepair, a)
	assert.Error(t, a.UnmarshalGraphQL("Bogus"))
	assert.Error(t, a.UnmarshalGraphQL(42))
}
