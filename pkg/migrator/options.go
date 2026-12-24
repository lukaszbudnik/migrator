package migrator

import (
	"io/fs"
)

type options struct {
	fsys             fs.FS
	fsysSet          bool
	metrics          Metrics
	connectorFactory ConnectorFactory
	loaderFactory    LoaderFactory
	notifierFactory  NotifierFactory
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

// WithConnectorFactory overrides the default database connector factory.
func WithConnectorFactory(f ConnectorFactory) Option {
	return func(o *options) {
		o.connectorFactory = f
	}
}

// WithLoaderFactory overrides the default migration loader factory.
func WithLoaderFactory(f LoaderFactory) Option {
	return func(o *options) {
		o.loaderFactory = f
	}
}

// WithNotifierFactory overrides the default webhook notifier factory.
func WithNotifierFactory(f NotifierFactory) Option {
	return func(o *options) {
		o.notifierFactory = f
	}
}
