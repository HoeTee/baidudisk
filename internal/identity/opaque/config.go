package opaque

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type Mode string

const (
	Off        Mode = "off"
	Migrate    Mode = "migrate"
	OpaqueOnly Mode = "opaque_only"

	Suite = 1
)

type KSF struct {
	Memory      uint32 `json:"memoryKib"`
	Iterations  uint32 `json:"iterations"`
	Parallelism uint32 `json:"parallelism"`
}

func (k KSF) valid() bool {
	return k.Memory >= 8*k.Parallelism && k.Memory <= 2*1024*1024 &&
		k.Iterations >= 1 && k.Iterations <= 20 && k.Parallelism >= 1 && k.Parallelism <= 16
}

type Config struct {
	Mode  Mode
	KSF   KSF
	setup []byte
}

func LoadConfig(lookup func(string) string, passwordEnabled bool) (Config, error) {
	const prefix = "OXICLOUD_AUTH_OPAQUE_"
	config := Config{Mode: Off, KSF: KSF{Memory: 47104, Iterations: 1, Parallelism: 1}}
	switch strings.ToLower(strings.TrimSpace(lookup(prefix + "MODE"))) {
	case "", "off", "disabled":
	case "migrate":
		config.Mode = Migrate
	case "opaque_only", "opaque-only":
		config.Mode = OpaqueOnly
	default:
		return Config{}, errors.New("invalid OPAQUE mode")
	}
	if !passwordEnabled {
		config.Mode = Off
	}
	for _, parameter := range []struct {
		name  string
		value *uint32
	}{
		{"KSF_MEMORY_KIB", &config.KSF.Memory},
		{"KSF_ITERATIONS", &config.KSF.Iterations},
		{"KSF_PARALLELISM", &config.KSF.Parallelism},
	} {
		if input := lookup(prefix + parameter.name); input != "" {
			n, err := strconv.ParseUint(input, 10, 32)
			if err != nil {
				return Config{}, fmt.Errorf("invalid OPAQUE %s", parameter.name)
			}
			*parameter.value = uint32(n)
		}
	}
	if !config.KSF.valid() {
		return Config{}, errors.New("invalid OPAQUE KSF parameters")
	}
	if config.Mode != Off {
		var err error
		config.setup, err = base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(lookup(prefix + "SERVER_SETUP")))
		if err != nil || len(config.setup) != 128 {
			return Config{}, errors.New("OPAQUE requires a valid opaque-ke v3 ServerSetup")
		}
	}
	return config, nil
}
