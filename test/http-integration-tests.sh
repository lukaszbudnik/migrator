#!/bin/bash

# stop on error
set -e

function cleanup {
    rm versions.txt || true
    rm create_version.txt || true
    rm tenants.txt || true
    rm create_tenant.txt || true
    rm pending.txt || true
    rm status.txt || true
    rm metrics.txt || true
}

# use migrator service built from local branch
MIGRATOR_PORT=8282

# used in create* methods
COMMIT_SHA=$(git rev-list -1 HEAD)

echo "------------------------------------------------------------------------------"
echo "0. migrator info"

curl -s http://localhost:$MIGRATOR_PORT | jq '.'

# 1. Fetch migrator versions

echo "------------------------------------------------------------------------------"
echo "1. About to fetch migrator versions..."
cat <<EOF | tr -d "\n" > versions.txt
{
  "query": "
  query Versions {
    versions {
        id,
        name,
        status,
        created,
      }
  }",
  "operationName": "Versions"
}
EOF
versions=$(curl -s -d @versions.txt http://localhost:$MIGRATOR_PORT/v2/service | jq -r ".data.versions")

versions_count_before=$(echo $versions | jq length)
echo "Number of versions in migrator: $versions_count_before"

# 2. Fetch tenants

echo "------------------------------------------------------------------------------"
echo "2. About to fetch tenants..."
cat <<EOF | tr -d "\n" > tenants.txt
{
  "query": "
  query Tenants {
    tenants {
        name
      }
  }",
  "operationName": "Tenants"
}
EOF
tenants=$(curl -s -d @tenants.txt http://localhost:$MIGRATOR_PORT/v2/service | jq -r ".data.tenants")

tenants_count_before=$(echo $tenants | jq length)
echo "Number of tenants in migrator: $tenants_count_before"

# 3. Create new migrator version

echo "------------------------------------------------------------------------------"
echo "3. About to create new migrator version..."
VERSION_NAME="create-version-$COMMIT_SHA-$RANDOM"
cat <<EOF | tr -d "\n" > create_version.txt
{
  "query": "
  mutation CreateVersion(\$input: VersionInput!) {
    createVersion(input: \$input) {
      version {
        id,
        name,
        status,
      }
      summary {
        status
        startedAt
        duration
        tenants
        failedTenants
        failedMigrations
        migrationsGrandTotal
        scriptsGrandTotal
      }
    }
  }",
  "operationName": "CreateVersion",
  "variables": {
    "input": {
      "versionName": "$VERSION_NAME"
    }
  }
}
EOF
version_create=$(curl -s -d @create_version.txt http://localhost:$MIGRATOR_PORT/v2/service | jq -r '.data.createVersion')
version_create_name=$(echo $version_create | jq -r '.version.name')

if [ "$version_create_name" != "$VERSION_NAME" ]; then
    >&2 echo "Version created with name '$version_create_name' but expected to be '$VERSION_NAME'"
    cleanup
    exit 1
fi
echo "New version successfully created"
echo $version_create | jq '.'

# 4. Fetch migrator versions - will now contain version created above

echo "------------------------------------------------------------------------------"
echo "4. About to fetch migrator versions..."
versions=$(curl -s -d @versions.txt http://localhost:$MIGRATOR_PORT/v2/service | jq -r ".data.versions")
versions_count=$(echo $versions | jq length)

if [ "$versions_count" -le "$versions_count_before" ]; then
    >&2 echo "Versions count '$versions_count' should be greater than '$versions_count_before'"
    cleanup
    exit 1
fi

echo "Number of versions in migrator: $versions_count"

# 5. Create new tenant

echo "------------------------------------------------------------------------------"
echo "5. About to create new tenant..."
TENANT_NAME="newcustomer$RANDOM"
VERSION_NAME="create-tenant-$TENANT_NAME"
cat <<EOF | tr -d "\n" > create_tenant.txt
{
  "query": "
  mutation CreateTenant(\$input: TenantInput!) {
    createTenant(input: \$input) {
      version {
        id,
        name,
        status,
      }
      summary {
        status
        startedAt
        duration
        tenants
        failedTenants
        failedMigrations
        migrationsGrandTotal
        scriptsGrandTotal
      }
    }
  }",
  "operationName": "CreateTenant",
  "variables": {
    "input": {
      "versionName": "$VERSION_NAME",
      "tenantName": "$TENANT_NAME"
    }
  }
}
EOF
tenant_create=$(curl -s -d @create_tenant.txt http://localhost:$MIGRATOR_PORT/v2/service | jq -r '.data.createTenant')
tenant_create_version_name=$(echo $tenant_create | jq -r '.version.name')

if [ "$tenant_create_version_name" != "$VERSION_NAME" ]; then
    >&2 echo "Version created with name '$tenant_create_version_name' but expected to be '$VERSION_NAME'"
    cleanup
    exit 1
fi
echo "New tenant successfully created"
echo $tenant_create | jq '.'

# 6. Fetch tenants - will now contain tenant create above

echo "------------------------------------------------------------------------------"
echo "6. About to fetch tenants..."
tenants=$(curl -s -d @tenants.txt http://localhost:$MIGRATOR_PORT/v2/service | jq -r ".data.tenants")
tenants_count=$(echo $tenants | jq length)

if [ "$tenants_count" -le "$tenants_count_before" ]; then
    >&2 echo "Tenant count '$tenants_count' should be greater than '$tenants_count_before'"
    cleanup
    exit 1
fi

echo "Number of tenants: $tenants_count"

# 6b. Query pending migrations and status overview
echo "------------------------------------------------------------------------------"
echo "6b. Checking pending migrations and status overview..."
cat <<EOF | tr -d "\n" > pending.txt
{
  "query": "
  query Pending {
    pending {
      schema
      name
      migrationType
      sourceDir
      file
      checkSum
    }
  }",
  "operationName": "Pending"
}
EOF
pending_resp=$(curl -s -d @pending.txt http://localhost:$MIGRATOR_PORT/v2/service)
pending_len=$(echo "$pending_resp" | jq '.data.pending | length')
echo "Pending migrations count (including scripts): $pending_len"

cat <<EOF | tr -d "\n" > status.txt
{
  "query": "
  query Status {
    status {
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
      }
    }
  }",
  "operationName": "Status"
}
EOF
status_resp=$(curl -s -d @status.txt http://localhost:$MIGRATOR_PORT/v2/service | jq -r '.data.status')
status_total_tenants=$(echo "$status_resp" | jq -r '.totalTenants')
status_last_ver_status=$(echo "$status_resp" | jq -r '.lastVersionStatus')
if [ "$status_total_tenants" -ne "$tenants_count" ]; then
    >&2 echo "Status totalTenants '$status_total_tenants' does not match tenants count '$tenants_count'"
    cleanup
    exit 1
fi
if [ "$status_last_ver_status" != "completed" ]; then
    >&2 echo "Status lastVersionStatus expected 'completed' but got '$status_last_ver_status'"
    cleanup
    exit 1
fi
echo "Status overview verified:"
echo "$status_resp" | jq '{totalTenants, upToDateTenants, outOfDateTenants, failedTenants, totalPendingMigrations, checksumValid, lastVersionStatus}'

echo "------------------------------------------------------------------------------"

echo "7. Checking if Prometheus metrics are exposed"

curl -s http://localhost:$MIGRATOR_PORT/metrics > metrics.txt

grep '^migrator_gin_tenants_created' metrics.txt
grep '^migrator_gin_versions_created' metrics.txt
grep '^migrator_gin_migrations_applied{type="single_migrations"}' metrics.txt
grep '^migrator_gin_migrations_applied{type="single_scripts"}' metrics.txt
grep '^migrator_gin_migrations_applied{type="tenant_migrations_total"}' metrics.txt
grep '^migrator_gin_migrations_applied{type="tenant_scripts_total"}' metrics.txt
grep '^migrator_gin_pending_migrations' metrics.txt
grep '^migrator_gin_tenants_out_of_date' metrics.txt
grep '^migrator_gin_tenants_failed' metrics.txt

echo "------------------------------------------------------------------------------"

echo "8. Calling health checks"

curl -s http://localhost:$MIGRATOR_PORT/health | jq '.'

echo "------------------------------------------------------------------------------"

echo "All good!"

cleanup
