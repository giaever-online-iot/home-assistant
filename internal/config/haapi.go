package config

import (
	"errors"
	"fmt"
	"strconv"
)

// haAPIDefaultPort is HA's default port and the one the snap publishes under
// model B (W-15 D4).
const haAPIDefaultPort = 8123

// HAPort is the port the launcher calls HA's API on, at 127.0.0.1: always
// 8123 under model B, else ha-api.port (default 8123) (W-15 D4, D7).
func (c Config) HAPort() int {
	if c.Network == addonsNetworkName {
		return haAPIDefaultPort
	}
	if n, err := strconv.Atoi(c.HAAPIPort); err == nil && n >= 1 && n <= 65535 {
		return n
	}
	return haAPIDefaultPort
}

// validateHAAPI rejects every ha-api.* key but port, without its value
// (W-15 D2b), checks the port, and warns when model B ignores it (D4).
func (c Config) validateHAAPI() (warnings []string, err error) {
	if len(c.HAAPIKeys) > 0 {
		return nil, fmt.Errorf("ha-api.%s is not a snap option; store the HA token with: sudo home-assistant.api-token set (see README)", c.HAAPIKeys[0])
	}
	if c.HAAPIPort == "" {
		return nil, nil
	}
	if !validPort(c.HAAPIPort) {
		return nil, errors.New("ha-api.port must be a port number from 1 to 65535")
	}
	if c.Network == addonsNetworkName && c.HAAPIPort != strconv.Itoa(haAPIDefaultPort) {
		warnings = append(warnings, fmt.Sprintf("ha-api.port=%s is ignored under docker.network=%q: the snap publishes Home Assistant on 8123 and calls it there", c.HAAPIPort, addonsNetworkName))
	}
	return warnings, nil
}
