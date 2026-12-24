package main

import (
	"context"
	"embed"
	"fmt"
	"log"
	"os"

	"github.com/lukaszbudnik/migrator/v2027/pkg/migrator"
)

//go:embed migrations
var migrationsFS embed.FS

func run(ctx context.Context, dsn string, opts ...migrator.Option) error {
	cfg := &migrator.Config{
		BaseLocation:     "migrations",
		Driver:           "postgres",
		DataSource:       dsn,
		SingleMigrations: []string{"ref"},
		TenantMigrations: []string{"tenants"},
	}

	allOpts := append([]migrator.Option{migrator.WithFS(migrationsFS)}, opts...)
	m, err := migrator.New(ctx, cfg, allOpts...)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := m.Close(); closeErr != nil {
			log.Printf("close migrator: %v", closeErr)
		}
	}()

	res, err := m.Apply(ctx, migrator.ApplyOptions{
		VersionName: "embed-example-v1",
		Action:      migrator.ActionApply,
		DryRun:      false,
	})
	if err != nil {
		return err
	}

	st, err := m.Status(ctx, nil)
	if err != nil {
		return err
	}

	fmt.Printf("applied %d migration(s); %d/%d tenants up to date\n",
		res.Summary.MigrationsGrandTotal, st.UpToDateTenants, st.TotalTenants)
	return nil
}

func main() {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "user=postgres password=supersecret dbname=migrator host=127.0.0.1 port=5432 sslmode=disable"
	}
	if err := run(context.Background(), dsn); err != nil {
		log.Fatal(err)
	}
}
