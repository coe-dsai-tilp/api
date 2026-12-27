package config

import (
	"errors"
	"os"
	"time"
)

// Worker is the configuration of cmd/worker. It needs no identity provider and
// no secrets of the API.
type Worker struct {
	DatabaseURL string        // DATABASE_URL, required
	Interval    time.Duration // WORKER_INTERVAL, default 1m
}

// LoadWorker reads and checks the configuration of the worker.
func LoadWorker() (Worker, error) {
	c := Worker{DatabaseURL: os.Getenv("DATABASE_URL"), Interval: time.Minute}
	if c.DatabaseURL == "" {
		return c, errors.New("DATABASE_URL is not set")
	}
	if s := os.Getenv("WORKER_INTERVAL"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < time.Second || d > time.Hour {
			return c, errors.New("WORKER_INTERVAL must be a duration from 1s through 1h, such as 30s")
		}
		c.Interval = d
	}
	return c, nil
}
