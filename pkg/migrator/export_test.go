package migrator

import (
	"github.com/lukaszbudnik/migrator/v5/db"
	"github.com/lukaszbudnik/migrator/v5/loader"
	"github.com/lukaszbudnik/migrator/v5/notifications"
)

// Test-only factory injection hooks for package migrator_test; excluded from
// the public package API.
var (
	WithConnectorFactoryForTest func(db.Factory) Option            = withConnectorFactory
	WithLoaderFactoryForTest    func(loader.Factory) Option        = withLoaderFactory
	WithNotifierFactoryForTest  func(notifications.Factory) Option = withNotifierFactory
)
