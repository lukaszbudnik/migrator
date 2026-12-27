package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type actionMetadata struct {
	Name        string `yaml:"name"`
	Author      string `yaml:"author"`
	Description string `yaml:"description"`
	Branding    struct {
		Icon  string `yaml:"icon"`
		Color string `yaml:"color"`
	} `yaml:"branding"`
	Inputs map[string]struct {
		Description string `yaml:"description"`
		Required    bool   `yaml:"required"`
		Default     string `yaml:"default"`
	} `yaml:"inputs"`
	Outputs map[string]struct {
		Description string `yaml:"description"`
		Value       string `yaml:"value"`
	} `yaml:"outputs"`
	Runs struct {
		Using string `yaml:"using"`
		Steps []struct {
			ID    string            `yaml:"id"`
			Name  string            `yaml:"name"`
			Shell string            `yaml:"shell"`
			Env   map[string]string `yaml:"env"`
			Run   string            `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"runs"`
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	return filepath.Clean(filepath.Join(wd, ".."))
}

func TestGitHubActionMetadataAndSecurityInvariants(t *testing.T) {
	root := repoRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, "action.yml"))
	require.NoError(t, err)

	var meta actionMetadata
	require.NoError(t, yaml.Unmarshal(raw, &meta))

	assert.Equal(t, "Migrator Database Migrations", meta.Name)
	assert.NotEmpty(t, meta.Author)
	assert.NotEmpty(t, meta.Description)
	assert.LessOrEqual(t, len(meta.Description), 125, "GitHub Marketplace requires action description <= 125 chars")
	assert.Equal(t, "database", meta.Branding.Icon)
	assert.Equal(t, "blue", meta.Branding.Color)
	assert.Equal(t, "composite", meta.Runs.Using)
	require.NotEmpty(t, meta.Runs.Steps)

	expectedInputs := []string{
		"command",
		"config",
		"version-name",
		"tenant",
		"strict",
		"dry-run",
		"target-version",
		"continue-on-error",
		"sync",
		"source-dir",
		"migration-type",
		"timeout",
		"output",
		"termination-log",
		"version",
		"binary-path",
		"summary",
		"working-directory",
	}
	assert.Len(t, meta.Inputs, len(expectedInputs))
	for _, in := range expectedInputs {
		spec, ok := meta.Inputs[in]
		assert.True(t, ok, "missing input %q", in)
		assert.NotEmpty(t, spec.Description, "empty description for input %q", in)
	}

	expectedOutputs := []string{
		"ok",
		"exit-code",
		"error-code",
		"error",
		"version-id",
		"version-status",
		"migrations-applied",
		"scripts-applied",
		"failed-tenants",
		"failed-migrations",
		"json",
	}
	assert.Len(t, meta.Outputs, len(expectedOutputs))
	for _, out := range expectedOutputs {
		spec, ok := meta.Outputs[out]
		assert.True(t, ok, "missing output %q", out)
		assert.NotEmpty(t, spec.Description, "empty description for output %q", out)
		assert.Equal(t, fmt.Sprintf("${{ steps.run.outputs.%s }}", out), spec.Value)
	}

	var runStepEnv map[string]string
	for _, step := range meta.Runs.Steps {
		// Prevent script injection via direct GitHub Actions expression interpolation in run blocks.
		assert.NotContains(t, step.Run, "${{ inputs.", "step %q must pass inputs via env, not inline expression interpolation", step.Name)
		assert.NotContains(t, step.Run, "${{ github.", "step %q must pass github context via env, not inline expression interpolation", step.Name)
		if step.ID == "run" {
			runStepEnv = step.Env
			assert.Equal(t, "bash", step.Shell)
		}
	}
	require.NotNil(t, runStepEnv, "expected composite step with id 'run'")

	for _, in := range expectedInputs {
		envKey := "INPUT_" + strings.ToUpper(strings.ReplaceAll(in, "-", "_"))
		assert.Equal(t, fmt.Sprintf("${{ inputs.%s }}", in), runStepEnv[envKey], "missing env mapping %s", envKey)
	}
	assert.Equal(t, "${{ github.action_path }}", runStepEnv["GITHUB_ACTION_PATH"])
	assert.Equal(t, "${{ github.sha }}", runStepEnv["GITHUB_SHA"])

	scriptInfo, err := os.Stat(filepath.Join(root, ".github", "action", "run.sh"))
	require.NoError(t, err)
	assert.False(t, scriptInfo.IsDir())
}
