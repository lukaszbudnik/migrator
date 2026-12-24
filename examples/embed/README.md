# Embedded Migrations Example (`//go:embed`)

This example shows how to embed SQL migrations directly into a Go binary using `//go:embed` and run them with `github.com/lukaszbudnik/migrator/v2027/pkg/migrator`.

## Run tests (no database required)

```bash
go test -v ./examples/embed
```

## Run against PostgreSQL

Start the local test containers from the repository root and run the example:

```bash
docker compose -f test/docker-compose-it.yaml up -d --wait postgres
DATABASE_URL="user=postgres password=supersecret dbname=migrator host=127.0.0.1 port=5432 sslmode=disable" \
  go run ./examples/embed
```
