package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/lukaszbudnik/migrator/v5/common"
	"github.com/lukaszbudnik/migrator/v5/config"
	"github.com/lukaszbudnik/migrator/v5/metrics"
	"github.com/lukaszbudnik/migrator/v5/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v5/server"
	"github.com/lukaszbudnik/migrator/v5/types"
)

const (
	// DefaultConfigFile defines default file name of migrator configuration file
	DefaultConfigFile = "migrator.yaml"
)

// GitRef stores git branch/tag, value injected during production build
var GitRef string

// GitSha stores git commit sha, value injected during production build
var GitSha string

func main() {
	versionInfo := &types.VersionInfo{Release: GitRef, Sha: GitSha, APIVersions: []types.APIVersion{types.APIV2}}

	common.Log("INFO", "migrator %+v", versionInfo)

	flag := flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	buf := new(bytes.Buffer)
	flag.SetOutput(buf)

	var configFile string
	flag.StringVar(&configFile, "configFile", DefaultConfigFile, "path to migrator configuration yaml file")

	if err := flag.Parse(os.Args[1:]); err != nil {
		common.Log("ERROR", "%v", buf.String())
		os.Exit(1)
	}

	cfg, err := config.FromFile(configFile)
	if err != nil {
		common.Log("ERROR", "Error reading config file: %v", err)
		os.Exit(1)
	}

	newService := func(ctx context.Context, cfg *config.Config, m metrics.Metrics) (migrator.Service, error) {
		return migrator.New(ctx, cfg, migrator.WithMetrics(m))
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

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			common.Log("ERROR", "Error starting migrator: %v", err)
		}
	case <-sigCtx.Done():
		common.Log("INFO", "Shutting down migrator server...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			common.Log("ERROR", "Error shutting down migrator server: %v", err)
		}
	}
}
