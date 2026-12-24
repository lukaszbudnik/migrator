package migrator

import (
	"io/fs"

	"github.com/lukaszbudnik/migrator/v2027/db"
	"github.com/lukaszbudnik/migrator/v2027/loader"
	"github.com/lukaszbudnik/migrator/v2027/notifications"
)

type options struct {
	fsys             fs.FS
	fsysSet          bool
	metrics          Metrics
	connectorFactory db.Factory
	loaderFactory    loader.Factory
	notifierFactory  notifications.Factory
}

// Option customizes a Migrator instance constructed by New.
type Option func(*options)

// WithFS configures migrator to load migrations from the provided fs.FS
// (for example, an embed.FS via //go:embed or fstest.MapFS in tests).
// When BaseLocation is empty, it defaults to ".".
func WithFS(fsys fs.FS) Option {
	return func(o *options) {
		o.fsys = fsys
		o.fsysSet = true
	}
}

// WithMetrics attaches a Prometheus or custom metrics sink.
func WithMetrics(m Metrics) Option {
	return func(o *options) {
		o.metrics = m
	}
}

func withConnectorFactory(f db.Factory) Option {
	return func(o *options) {
		o.connectorFactory = f
	}
}

func withLoaderFactory(f loader.Factory) Option {
	return func(o *options) {
		o.loaderFactory = f
	}
}

func withNotifierFactory(f notifications.Factory) Option {
	return func(o *options) {
		o.notifierFactory = f
	}
}
