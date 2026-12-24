package main

import (
	"bytes"
	"context"
	"flag"
	"os"

	"github.com/gin-gonic/gin"
	"github.com/lukaszbudnik/migrator/v2027/common"
	"github.com/lukaszbudnik/migrator/v2027/config"
	"github.com/lukaszbudnik/migrator/v2027/metrics"
	"github.com/lukaszbudnik/migrator/v2027/pkg/migrator"
	"github.com/lukaszbudnik/migrator/v2027/server"
	"github.com/lukaszbudnik/migrator/v2027/types"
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
	g := server.CreateRouterAndPrometheus(versionInfo, cfg, newService)
	if err := g.Run(":" + server.GetPort(cfg)); err != nil {
		common.Log("ERROR", "Error starting migrator: %v", err)
	}
}
