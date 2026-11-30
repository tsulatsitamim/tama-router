package config

import (
	"os"
	"strconv"
	"strings"
)

type Config struct {
	ListenAddr string
	AdminToken string
	DataDir    string
	PublicURL  string
}

func Load() Config {
	cfg := Config{
		ListenAddr: env("LISTEN_ADDR", ":8080"),
		AdminToken: env("ADMIN_TOKEN", "change-me"),
		DataDir:    env("DATA_DIR", "./data"),
		PublicURL:  strings.TrimRight(env("PUBLIC_URL", "http://localhost:8080"), "/"),
	}
	return cfg
}

func env(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func EnvInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}
