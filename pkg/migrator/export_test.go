package migrator

import (
	"github.com/lukaszbudnik/migrator/db"
	"github.com/lukaszbudnik/migrator/loader"
	"github.com/lukaszbudnik/migrator/notifications"
)

// Test-only factory injection hooks for package migrator_test; excluded from
// the public package API.
var (
	WithConnectorFactoryForTest func(db.Factory) Option            = withConnectorFactory
	WithLoaderFactoryForTest    func(loader.Factory) Option        = withLoaderFactory
	WithNotifierFactoryForTest  func(notifications.Factory) Option = withNotifierFactory
)
