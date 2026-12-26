package config

import "github.com/Twigpine/zero/internal/fsutil"

// readConfigFile reads a config file, which people also edit by hand.
func readConfigFile(path string) ([]byte, error) {
	return fsutil.ReadTextFile(path)
}
