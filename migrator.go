package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lukaszbudnik/migrator/v5/cli"
	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/metrics"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v5/server"
	"github.com/lukaszbudnik/migrator/v5/types"
)

const (
	// DefaultConfigFile defines default file name of migrator configuration file
	DefaultConfigFile = cli.DefaultConfigFile
)

// GitRef stores git branch/tag, value injected during production build
var GitRef string

// GitSha stores git commit sha, value injected during production build
var GitSha string

func runServer(ctx context.Context, versionInfo *types.VersionInfo, cfg *config.Config) error {
	common.Log("INFO", "migrator %+v", versionInfo)

	newService := func(sCtx context.Context, sCfg *config.Config, m metrics.Metrics) (migrator.Service, error) {
		return migrator.New(sCtx, sCfg, migrator.WithMetrics(m))
	}

	gin.SetMode(gin.ReleaseMode)
	g, closeService := server.CreateRouterAndPrometheusWithClose(versionInfo, cfg, newService)
	defer func() {
		if err := closeService(); err != nil {
			common.Log("ERROR", "Error closing migrator service: %v", err)
		}
	}()

	srv := &http.Server{
		Addr:    ":" + server.GetPort(cfg),
		Handler: g,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		common.Log("INFO", "Shutting down migrator server...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			common.Log("ERROR", "Error shutting down migrator server: %v", err)
			return err
		}
		return nil
	}
}

func main() {
	versionInfo := &types.VersionInfo{Release: GitRef, Sha: GitSha, APIVersions: []types.APIVersion{types.APIV2}}

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	code := cli.Run(sigCtx, os.Args[1:], os.Stdout, os.Stderr, cli.Dependencies{
		VersionInfo: versionInfo,
		Serve:       runServer,
		SignalErr:   sigCtx.Err,
	})
	os.Exit(code)
}
