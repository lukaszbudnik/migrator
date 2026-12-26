package data

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/graph-gophers/graphql-go"
	"github.com/lukaszbudnik/migrator/v5/types"
)

func TestTenants(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "Tenants"
	query := `query Tenants {
      tenants {
        name
      }
    }`
	variables := map[string]interface{}{}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := len(jsonMap["tenants"].([]interface{}))
	assert.Equal(t, 3, results)
}

func TestVersions(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "Versions"
	query := `query Versions {
      versions {
        id
        name
        created
      }
    }`
	variables := map[string]interface{}{}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	versions := jsonMap["versions"].([]interface{})
	results := len(versions)

	assert.Equal(t, 3, results)
	assert.Equal(t, "a", versions[0].(map[string]interface{})["name"])
	assert.Equal(t, "bb", versions[1].(map[string]interface{})["name"])
	assert.Equal(t, "ccc", versions[2].(map[string]interface{})["name"])
}

func TestVersionsByFile(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "Versions"
	query := `query Versions($file: String) {
      versions(file: $file) {
        id
        name
        created
      }
    }`
	variables := map[string]interface{}{
		"file": "config/202002180000.sql",
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	versions := jsonMap["versions"].([]interface{})
	results := len(versions)

	assert.Equal(t, 1, results)
	assert.Equal(t, "a", versions[0].(map[string]interface{})["name"])
}

func TestVersionByID(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "Version"
	query := `query Version($id: Int!) {
      version(id: $id) {
        id
        created
        dbMigrations {
          file
          schema
          migrationType
        }
      }
    }`
	variables := map[string]interface{}{
		"id": 1234,
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	version := jsonMap["version"].(map[string]interface{})
	dbMigrations := version["dbMigrations"].([]interface{})
	// json.Unmarshal actually creates float64 for all number, but this is only unit test
	assert.Equal(t, float64(1234), version["id"])
	assert.Nil(t, version["name"])
	assert.NotNil(t, version["created"])
	assert.Equal(t, 5, len(dbMigrations))
	lastDBMigration := dbMigrations[4].(map[string]interface{})
	assert.Equal(t, "tenants/202002180000.sql", lastDBMigration["file"])
	assert.Equal(t, "TenantMigration", lastDBMigration["migrationType"])
	assert.Equal(t, "xyz", lastDBMigration["schema"])
}

func TestSourceMigrationsNoFilters(t *testing.T) {

	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "SourceMigrations"
	query := `query SourceMigrations {
      sourceMigrations {
        name,
        migrationType,
        sourceDir,
      	file,
      	contents,
        checkSum
      }
    }`
	variables := map[string]interface{}{}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := len(jsonMap["sourceMigrations"].([]interface{}))
	assert.Equal(t, 5, results)
}

func TestSourceMigrationsTypeFilter(t *testing.T) {

	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "SourceMigrations"
	query := `query SourceMigrations($filters: SourceMigrationFilters) {
	    sourceMigrations(filters: $filters) {
	      name,
	      migrationType,
	      sourceDir,
	    	file,
	    	contents,
	      checkSum
	    }
  }`
	variables := map[string]interface{}{
		"filters": map[string]interface{}{
			"migrationType": "SingleMigration",
		},
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := jsonMap["sourceMigrations"].([]interface{})
	migration := results[0].(map[string]interface{})
	assert.Equal(t, "SingleMigration", migration["migrationType"])
}

func TestSourceMigrationsTypeSourceDirFilter(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "SourceMigrations"
	query := `query SourceMigrations($filters: SourceMigrationFilters) {
	    sourceMigrations(filters: $filters) {
	      name,
	      migrationType,
	      sourceDir,
	    	file,
	    	contents,
	      checkSum
	    }
  }`
	variables := map[string]interface{}{
		"filters": map[string]interface{}{
			"migrationType": "SingleMigration",
			"sourceDir":     "source",
		},
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := jsonMap["sourceMigrations"].([]interface{})
	migration := results[0].(map[string]interface{})
	assert.Equal(t, "SingleMigration", migration["migrationType"])
	assert.Equal(t, "source", migration["sourceDir"])
}

func TestSourceMigrationsTypeSourceDirNameFilter(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "SourceMigrations"
	query := `query SourceMigrations($filters: SourceMigrationFilters) {
	    sourceMigrations(filters: $filters) {
	      name,
	      migrationType,
	      sourceDir,
	    	file,
	    	contents,
	      checkSum
	    }
  }`
	variables := map[string]interface{}{
		"filters": map[string]interface{}{
			"migrationType": "SingleMigration",
			"name":          "201602220001.sql",
		},
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := jsonMap["sourceMigrations"].([]interface{})
	migration := results[0].(map[string]interface{})
	assert.Equal(t, "SingleMigration", migration["migrationType"])
	assert.Equal(t, "201602220001.sql", migration["name"])
}

func TestSourceMigrationsTypeNameFilter(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "SourceMigrations"
	query := `query SourceMigrations($filters: SourceMigrationFilters) {
	    sourceMigrations(filters: $filters) {
	      name,
	      migrationType,
	      sourceDir,
	    	file,
	    	contents,
	      checkSum
	    }
  }`
	variables := map[string]interface{}{
		"filters": map[string]interface{}{
			"file": "config/201602220001.sql",
		},
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := len(jsonMap["sourceMigrations"].([]interface{}))
	assert.Equal(t, 1, results)
}

func TestSourceMigration(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "SourceMigration"
	query := `query SourceMigration($file: String!) {
	    sourceMigration(file: $file) {
	      name,
	      migrationType,
	      sourceDir,
	    	file
	    }
  }`
	variables := map[string]interface{}{
		"file": "config/201602220001.sql",
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := jsonMap["sourceMigration"].(map[string]interface{})
	assert.Equal(t, "config/201602220001.sql", results["file"])
	assert.NotNil(t, "201602220001.sql", results["name"])
	assert.NotNil(t, "SingleMigration", results["migrationType"])
	assert.NotNil(t, "config", results["sourceDir"])
	// we return only 4 fields in above query others should be nil
	assert.Nil(t, results["contents"])
	assert.Nil(t, results["checkSum"])
}

func TestDBMigration(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "DBMigration"
	query := `query DBMigration($id: Int!) {
	    dbMigration(id: $id) {
        name,
        migrationType,
        sourceDir,
      	file,
        checkSum,
        schema,
      	created
	    }
  }`
	variables := map[string]interface{}{
		"id": 123,
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := jsonMap["dbMigration"].(map[string]interface{})
	assert.Equal(t, "201602220000.sql", results["name"])
	assert.Equal(t, "SingleMigration", results["migrationType"])
	assert.Equal(t, "source", results["sourceDir"])
	assert.Equal(t, "source/201602220000.sql", results["file"])
	assert.Equal(t, "source", results["schema"])
	assert.Equal(t, "2016-02-22T16:41:01.000000123Z", results["created"])
	// we return all fields except contents - should be nil
	assert.Nil(t, results["contents"])
}

func TestComplexQueries(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "Data"
	query := `
  query Data($singleMigrationsFilters: SourceMigrationFilters, $tenantMigrationsFilters: SourceMigrationFilters) {
    singleTenantSourceMigrations: sourceMigrations(filters: $singleMigrationsFilters) {
      file
      migrationType
    }
    multiTenantSourceMigrations: sourceMigrations(filters: $tenantMigrationsFilters) {
      file
      migrationType
      checkSum
    }
    tenants {
      name
    }
  }
  `
	variables := map[string]interface{}{
		"singleMigrationsFilters": map[string]interface{}{
			"migrationType": "SingleMigration",
		},
		"tenantMigrationsFilters": map[string]interface{}{
			"migrationType": "TenantMigration",
		},
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	single := len(jsonMap["singleTenantSourceMigrations"].([]interface{}))
	assert.Equal(t, 1, single)
	multi := len(jsonMap["multiTenantSourceMigrations"].([]interface{}))
	assert.Equal(t, 1, multi)
	tenants := len(jsonMap["tenants"].([]interface{}))
	assert.Equal(t, 3, tenants)
}

func TestCreateVersionWithDefaults(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "CreateVersion"
	query := `mutation CreateVersion($input: VersionInput!) {
  createVersion(input: $input) {
    version {
      id,
      name,
    }
    summary {
      startedAt
      tenants
      migrationsGrandTotal
      scriptsGrandTotal
    }
  }
}`
	variables := map[string]interface{}{
		"input": map[string]interface{}{
			"versionName": "commit-sha",
		},
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := jsonMap["createVersion"].(map[string]interface{})

	// check version part
	version := results["version"].(map[string]interface{})
	assert.NotNil(t, version["id"])
	assert.NotNil(t, version["name"])
	// we return only 2 fields in above query others should be nil including dbMigrations
	assert.Nil(t, version["dbMigrations"])

	// check summary part
	summary := results["summary"].(map[string]interface{})
	assert.NotNil(t, summary["startedAt"])
	assert.NotNil(t, summary["tenants"])
	assert.NotNil(t, summary["migrationsGrandTotal"])
	assert.NotNil(t, summary["scriptsGrandTotal"])
	// we return only 4 fields in above query others should be nil including duration
	assert.Nil(t, summary["duration"])
}

func TestCreateVersionNonDefaultParams(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "CreateVersion"
	query := `mutation CreateVersion($input: VersionInput!) {
  createVersion(input: $input) {
    version {
      id,
      name,
      dbMigrations {
        id,
        file,
        schema
      }
    }
    summary {
      startedAt
      tenants
      migrationsGrandTotal
      scriptsGrandTotal
    }
  }
}`
	variables := map[string]interface{}{
		"input": map[string]interface{}{
			"action":      "Sync",
			"dryRun":      true,
			"versionName": "commit-sha",
		},
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := jsonMap["createVersion"].(map[string]interface{})

	// check version part
	version := results["version"].(map[string]interface{})
	assert.NotNil(t, version["id"])
	assert.NotNil(t, version["name"])
	// in this test we also fetch dbMigrations
	dbMigrations := version["dbMigrations"].([]interface{})
	assert.Equal(t, 5, len(dbMigrations))
	// for each migration we fetch only 3 fields
	dbMigration := dbMigrations[0].(map[string]interface{})
	assert.NotNil(t, dbMigration["id"])
	assert.NotNil(t, dbMigration["file"])
	assert.NotNil(t, dbMigration["schema"])
	// others should be nil
	assert.Nil(t, dbMigration["contents"])

	// check summary part
	summary := results["summary"].(map[string]interface{})
	assert.NotNil(t, summary["startedAt"])
	assert.NotNil(t, summary["tenants"])
	assert.NotNil(t, summary["migrationsGrandTotal"])
	assert.NotNil(t, summary["scriptsGrandTotal"])
	// we return only 4 fields in above query others should be nil including duration
	assert.Nil(t, summary["duration"])
}

func TestCreateTenantWithDefaults(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "CreateTenant"
	query := `mutation CreateTenant($input: TenantInput!) {
  createTenant(input: $input) {
    version {
      id,
      name,
    }
    summary {
      startedAt
      tenants
      migrationsGrandTotal
      scriptsGrandTotal
    }
  }
}`
	variables := map[string]interface{}{
		"input": map[string]interface{}{
			"versionName": "commit-sha",
			"tenantName":  "new-tenant",
		},
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := jsonMap["createTenant"].(map[string]interface{})

	// check version part
	version := results["version"].(map[string]interface{})
	assert.NotNil(t, version["id"])
	assert.NotNil(t, version["name"])
	// we return only 2 fields in above query others should be nil including dbMigrations
	assert.Nil(t, version["dbMigrations"])

	// check summary part
	summary := results["summary"].(map[string]interface{})
	assert.NotNil(t, summary["startedAt"])
	assert.NotNil(t, summary["tenants"])
	assert.NotNil(t, summary["migrationsGrandTotal"])
	assert.NotNil(t, summary["scriptsGrandTotal"])
	// we return only 4 fields in above query others should be nil including duration
	assert.Nil(t, summary["duration"])
}

func TestCreateTenantNonDefaultParams(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	opName := "CreateTenant"
	query := `mutation CreateTenant($input: TenantInput!) {
  createTenant(input: $input) {
    version {
      id,
      name,
      dbMigrations {
        id,
        file,
        schema
      }
    }
    summary {
      startedAt
      tenants
      migrationsGrandTotal
      scriptsGrandTotal
    }
  }
}`
	variables := map[string]interface{}{
		"input": map[string]interface{}{
			"action":      "Sync",
			"dryRun":      true,
			"versionName": "commit-sha",
			"tenantName":  "new-tenant",
		},
	}

	resp := schema.Exec(ctx, query, opName, variables)
	jsonMap := make(map[string]interface{})
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	results := jsonMap["createTenant"].(map[string]interface{})

	// check version part
	version := results["version"].(map[string]interface{})
	assert.NotNil(t, version["id"])
	assert.NotNil(t, version["name"])
	// in this test we also fetch dbMigrations
	dbMigrations := version["dbMigrations"].([]interface{})
	assert.Equal(t, 5, len(dbMigrations))
	// for each migration we fetch only 3 fields
	dbMigration := dbMigrations[0].(map[string]interface{})
	assert.NotNil(t, dbMigration["id"])
	assert.NotNil(t, dbMigration["file"])
	assert.NotNil(t, dbMigration["schema"])
	// others should be nil
	assert.Nil(t, dbMigration["contents"])

	// check summary part
	summary := results["summary"].(map[string]interface{})
	assert.NotNil(t, summary["startedAt"])
	assert.NotNil(t, summary["tenants"])
	assert.NotNil(t, summary["migrationsGrandTotal"])
	assert.NotNil(t, summary["scriptsGrandTotal"])
	// we return only 4 fields in above query others should be nil including duration
	assert.Nil(t, summary["duration"])
}

func TestValidateQueryValid(t *testing.T) {
	ctx := context.Background()

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: &mockedService{}}, opts...)

	query := `query Validate {
	  validate {
	    valid
	    offendingMigrations {
	      name
	      file
	      sourceDir
	      migrationType
	      checkSum
	    }
	  }
	}`

	resp := schema.Exec(ctx, query, "Validate", map[string]interface{}{})
	assert.Empty(t, resp.Errors)

	var jsonMap map[string]interface{}
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)

	validation := jsonMap["validate"].(map[string]interface{})
	assert.Equal(t, true, validation["valid"])
	assert.Empty(t, validation["offendingMigrations"].([]interface{}))
}

func TestValidateQueryOffendingMigrations(t *testing.T) {
	ctx := context.Background()

	mc := &mockedService{
		validateConfigured: true,
		validateValid:      false,
		offendingMigrations: []types.Migration{
			{
				Name:          "201602220000.sql",
				SourceDir:     "ref",
				File:          "ref/201602220000.sql",
				MigrationType: types.MigrationTypeSingleMigration,
				Contents:      "select 1",
				CheckSum:      "modified-sha",
			},
		},
	}

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: mc}, opts...)

	query := `query Validate {
	  validate {
	    valid
	    offendingMigrations {
	      name
	      file
	      sourceDir
	      migrationType
	      checkSum
	    }
	  }
	}`

	resp := schema.Exec(ctx, query, "Validate", map[string]interface{}{})
	assert.Empty(t, resp.Errors)

	var jsonMap map[string]interface{}
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)

	validation := jsonMap["validate"].(map[string]interface{})
	assert.Equal(t, false, validation["valid"])
	offending := validation["offendingMigrations"].([]interface{})
	assert.Len(t, offending, 1)
	first := offending[0].(map[string]interface{})
	assert.Equal(t, "ref/201602220000.sql", first["file"])
	assert.Equal(t, "modified-sha", first["checkSum"])
	assert.Equal(t, "SingleMigration", first["migrationType"])
}

func TestCreateVersionRepairAction(t *testing.T) {
	ctx := context.Background()
	mc := &mockedService{}

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: mc}, opts...)

	query := `mutation RepairVersion($input: VersionInput!) {
	  createVersion(input: $input) {
	    version {
	      id
	      name
	    }
	    summary {
	      migrationsGrandTotal
	    }
	  }
	}`
	variables := map[string]interface{}{
		"input": map[string]interface{}{
			"versionName": "repair-sha",
			"action":      "Repair",
			"dryRun":      false,
		},
	}

	resp := schema.Exec(ctx, query, "RepairVersion", variables)
	assert.Empty(t, resp.Errors)
	assert.Equal(t, types.ActionRepair, mc.lastAction)
	assert.Equal(t, "Repair", types.ActionRepair.String())
}

func TestPendingQueryAndFilters(t *testing.T) {
	ctx := context.Background()
	mc := &mockedService{
		pendingConfigured: true,
		pendingMigrations: []types.PendingMigration{
			{
				Schema:        "beta",
				Name:          "002.sql",
				MigrationType: types.MigrationTypeTenantMigration,
				SourceDir:     "tenants",
				File:          "tenants/002.sql",
				CheckSum:      "sha-002",
			},
		},
	}

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: mc}, opts...)

	query := `query Pending($filters: PendingMigrationFilters) {
	  pending(filters: $filters) {
	    schema
	    name
	    migrationType
	    sourceDir
	    file
	    checkSum
	  }
	}`
	variables := map[string]interface{}{
		"filters": map[string]interface{}{
			"tenant":        "beta",
			"sourceDir":     "tenants",
			"migrationType": "TenantMigration",
		},
	}

	resp := schema.Exec(ctx, query, "Pending", variables)
	assert.Empty(t, resp.Errors)
	assert.NotNil(t, mc.lastPendingFilters)
	assert.Equal(t, "beta", *mc.lastPendingFilters.Tenant)
	assert.Equal(t, "tenants", *mc.lastPendingFilters.SourceDir)
	assert.Equal(t, types.MigrationTypeTenantMigration, *mc.lastPendingFilters.MigrationType)

	var jsonMap map[string]interface{}
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)
	items := jsonMap["pending"].([]interface{})
	assert.Len(t, items, 1)
	first := items[0].(map[string]interface{})
	assert.Equal(t, "beta", first["schema"])
	assert.Equal(t, "tenants/002.sql", first["file"])
	assert.Equal(t, "TenantMigration", first["migrationType"])
}

func TestStatusQueryAndVersionStatuses(t *testing.T) {
	ctx := context.Background()
	lastVID := int32(7)
	lastVName := "v7-partial"
	lastVStatus := types.VersionStatusPartial
	tVID := int32(6)
	tVName := "v6-ok"

	mc := &mockedService{
		statusConfigured: true,
		statusOverview: types.StatusOverview{
			TotalTenants:           2,
			UpToDateTenants:        1,
			OutOfDateTenants:       1,
			FailedTenants:          1,
			TotalPendingMigrations: 1,
			ChecksumValid:          true,
			LastVersionID:          &lastVID,
			LastVersionName:        &lastVName,
			LastVersionStatus:      &lastVStatus,
			Tenants: []types.TenantStatus{
				{
					Tenant:             "bad_tenant",
					AppliedCount:       2,
					PendingCount:       1,
					UpToDate:           false,
					LastVersionID:      &tVID,
					LastVersionName:    &tVName,
					ChecksumMismatches: []string{},
					LastFailure: &types.FailureInfo{
						VersionID:   7,
						VersionName: "v7-partial",
						File:        "tenants/003.sql",
						Error:       "ERROR: relation already exists",
						Created:     graphql.Time{},
					},
				},
			},
		},
	}

	opts := []graphql.SchemaOpt{graphql.UseFieldResolvers()}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: mc}, opts...)

	query := `query Status($tenant: String) {
	  status(tenant: $tenant) {
	    totalTenants
	    upToDateTenants
	    outOfDateTenants
	    failedTenants
	    totalPendingMigrations
	    checksumValid
	    lastVersionId
	    lastVersionName
	    lastVersionStatus
	    tenants {
	      tenant
	      appliedCount
	      pendingCount
	      upToDate
	      lastVersionId
	      lastVersionName
	      checksumMismatches
	      lastFailure {
	        versionId
	        versionName
	        file
	        error
	        created
	      }
	    }
	  }
	  versions {
	    id
	    name
	    status
	  }
	}`

	resp := schema.Exec(ctx, query, "Status", map[string]interface{}{"tenant": "bad_tenant"})
	assert.Empty(t, resp.Errors)
	assert.NotNil(t, mc.lastStatusTenant)
	assert.Equal(t, "bad_tenant", *mc.lastStatusTenant)

	var jsonMap map[string]interface{}
	err := json.Unmarshal(resp.Data, &jsonMap)
	assert.Nil(t, err)

	st := jsonMap["status"].(map[string]interface{})
	assert.Equal(t, float64(2), st["totalTenants"])
	assert.Equal(t, float64(1), st["failedTenants"])
	assert.Equal(t, "partial", st["lastVersionStatus"])

	tenants := st["tenants"].([]interface{})
	assert.Len(t, tenants, 1)
	bad := tenants[0].(map[string]interface{})
	assert.Equal(t, "bad_tenant", bad["tenant"])
	assert.Equal(t, false, bad["upToDate"])
	lf := bad["lastFailure"].(map[string]interface{})
	assert.Equal(t, "tenants/003.sql", lf["file"])
	assert.Equal(t, "ERROR: relation already exists", lf["error"])

	versions := jsonMap["versions"].([]interface{})
	assert.Len(t, versions, 3)
	assert.Equal(t, "completed", versions[0].(map[string]interface{})["status"])
}

func TestCreateVersionUndoActionAndInputs(t *testing.T) {
	ctx := context.Background()
	mc := &mockedService{}
	schema := graphql.MustParseSchema(SchemaDefinition, &RootResolver{Service: mc}, graphql.UseFieldResolvers())

	mutation := `mutation UndoVersion($input: VersionInput!) {
	  createVersion(input: $input) {
	    version { id name status dbMigrations { status } }
	    summary { status }
	  }
	}`
	vars := map[string]interface{}{
		"input": map[string]interface{}{
			"versionName":     "undo-to-10",
			"action":          "Undo",
			"targetVersion":   10,
			"continueOnError": true,
			"dryRun":          true,
		},
	}
	resp := schema.Exec(ctx, mutation, "UndoVersion", vars)
	assert.Empty(t, resp.Errors)
	assert.Equal(t, types.ActionUndo, mc.lastAction)
	assert.Equal(t, "undo-to-10", mc.lastApplyOpts.VersionName)
	assert.Equal(t, types.ActionUndo, mc.lastApplyOpts.Action)
	require.NotNil(t, mc.lastApplyOpts.TargetVersion)
	assert.Equal(t, int32(10), *mc.lastApplyOpts.TargetVersion)
	assert.True(t, mc.lastApplyOpts.ContinueOnError)
	assert.True(t, mc.lastApplyOpts.DryRun)
	assert.Contains(t, string(resp.Data), `"status":"undone"`)
}
