package server

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/rangka-os/rangka-os/kernel/internal/cache"
	"github.com/rangka-os/rangka-os/kernel/internal/logx"
	"github.com/rangka-os/rangka-os/kernel/internal/meta"
	"github.com/rangka-os/rangka-os/kernel/internal/valkey"
)

// The operator's driver choices (contract 0136 §1).
const (
	EnvCacheDriver    = "RANGKA_CACHE_DRIVER"
	EnvRealtimeDriver = "RANGKA_REALTIME_DRIVER"
)

// ValkeySetup is what the environment chose for the cache and realtime (contract 0136 §1).
type ValkeySetup struct {
	Cache    string // memory or valkey
	Realtime string // postgres or valkey
	Config   valkey.Config
}

// Used reports whether either capability runs on Valkey.
func (v ValkeySetup) Used() bool { return v.Cache == "valkey" || v.Realtime == "valkey" }

// ValkeyDrivers reads RANGKA_CACHE_DRIVER, RANGKA_REALTIME_DRIVER and the RANGKA_VALKEY_* variables. Valkey is used
// only when the operator's environment names it: system.rk cache.driver: valkey or realtime.driver: valkey without it
// keeps the default (memory, postgres) with a warning, and system.rk cache.url is never read. An unknown driver, or
// valkey without a usable RANGKA_VALKEY_URL, is an error: the operator asked for something the kernel cannot do.
func ValkeyDrivers(reg *meta.Registry, getenv func(string) string) (ValkeySetup, []string, error) {
	var warns []string
	set := ValkeySetup{Cache: "memory", Realtime: "postgres"}
	switch d := strings.TrimSpace(getenv(EnvCacheDriver)); d {
	case "", "memory":
	case "valkey":
		set.Cache = d
	default:
		return set, nil, fmt.Errorf("cache: %s=%q: use memory or valkey", EnvCacheDriver, d)
	}
	switch d := strings.TrimSpace(getenv(EnvRealtimeDriver)); d {
	case "", "postgres":
	case "valkey":
		set.Realtime = d
	default:
		return set, nil, fmt.Errorf("realtime: %s=%q: use postgres or valkey", EnvRealtimeDriver, d)
	}
	cfg, ok, err := valkey.FromEnv(getenv)
	if set.Used() {
		if err != nil {
			return set, nil, fmt.Errorf("valkey: %w", err)
		}
		if !ok {
			return set, nil, fmt.Errorf("valkey: %s or %s is valkey, but %s is not set (contract 0136 §1)", EnvCacheDriver, EnvRealtimeDriver, valkey.EnvURL)
		}
		set.Config = cfg
	} else if ok {
		warns = append(warns, fmt.Sprintf("%s is set, but neither %s nor %s is valkey: Valkey is not used", valkey.EnvURL, EnvCacheDriver, EnvRealtimeDriver))
	}
	if reg != nil {
		if strCfg(reg, "cache.driver", "") == "valkey" && set.Cache != "valkey" {
			warns = append(warns, fmt.Sprintf("system.rk cache.driver is valkey, but %s is not: the cache stays in memory (contract 0136 §1)", EnvCacheDriver))
		}
		if strCfg(reg, "realtime.driver", "") == "valkey" && set.Realtime != "valkey" {
			warns = append(warns, fmt.Sprintf("system.rk realtime.driver is valkey, but %s is not: realtime stays on Postgres LISTEN/NOTIFY (contract 0136 §1)", EnvRealtimeDriver))
		}
		if strCfg(reg, "cache.url", "") != "" {
			warns = append(warns, fmt.Sprintf("system.rk cache.url is not read: the Valkey URL is the operator's %s (contract 0136 §1); remove it", valkey.EnvURL))
		}
	}
	return set, warns, nil
}

// newCache is the engine's cache: the Valkey driver when the environment chose it (system.rk cache.fallback: memory,
// the default, or none while Valkey is down), else memory of system.rk cache.max_mb.
func newCache(set ValkeySetup, c *valkey.Client, reg *meta.Registry, logf func(string, ...any)) cache.Cache {
	mem := cache.New(intCfg(reg, "cache.max_mb", 64))
	if set.Cache != "valkey" || c == nil {
		return mem
	}
	var fb cache.Cache = mem
	if strCfg(reg, "cache.fallback", "memory") == "none" {
		fb = nil
	}
	vc := cache.NewValkey(c, set.Config.Prefix+"cache:", fb)
	vc.Log = logf
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := vc.Check(ctx); err == nil {
		logf("cache: valkey at %s", c.Addr())
	}
	return vc
}

// newValkeyClient connects lazily to the environment's Valkey and registers its password with the log redactor.
func newValkeyClient(set ValkeySetup) *valkey.Client {
	if !set.Used() {
		return nil
	}
	logx.RegisterSecret(set.Config.Options.Password.Reveal())
	return valkey.New(set.Config.Options)
}
