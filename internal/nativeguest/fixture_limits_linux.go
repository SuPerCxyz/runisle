//go:build linux && !runisle_browser_fixture

package nativeguest

const (
	fixturePIDLimit    = "64"
	fixtureMemoryLimit = "134217728"
)

func initializeBrowserFixture() error { return nil }
