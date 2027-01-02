package config

import (
	"errors"
	"net/url"
	"os"
	"strings"
	"time"
)

// Worker is the configuration of cmd/worker. It needs no identity provider and
// no secrets of the API.
type Worker struct {
	DatabaseURL string        // DATABASE_URL, required
	Interval    time.Duration // WORKER_INTERVAL, default 1m
	ProblemBase string        // PROBLEM_BASE, the same as the API's

	// The files of the courses. Without them the Jobs about files stay queued.
	S3Endpoint    string // S3_ENDPOINT
	S3Region      string // S3_REGION
	S3AccessKey   string // S3_ACCESS_KEY
	S3SecretKey   string // S3_SECRET_KEY
	UploadsBucket string // S3_UPLOADS_BUCKET, the same as the API's
	ContentBucket string // S3_CONTENT_BUCKET, which the content host and the CDN read

	// Without a scanner no course is published, and the builds stay queued.
	ClamdAddress string // CLAMD_ADDRESS, tcp://host:port or unix:///path
	Dir          string // WORKER_DIR, where a ZIP is unpacked

	// Where the notes about rejected Runs go. Both or neither.
	ForumURL           string // FORUM_URL
	ForumCallbackToken string // FORUM_CALLBACK_TOKEN
}

// PublicCopies says whether the worker can take down and rebuild public files.
func (c Worker) PublicCopies() bool { return c.ContentBucket != "" }

// Builds says whether it can publish courses too.
func (c Worker) Builds() bool { return c.ContentBucket != "" && c.ClamdAddress != "" }

// LoadWorker reads and checks the configuration of the worker.
func LoadWorker() (Worker, error) {
	c := Worker{DatabaseURL: os.Getenv("DATABASE_URL"), Interval: time.Minute,
		ProblemBase: env("PROBLEM_BASE", "https://commons.example/problems/"),
		S3Endpoint:  env("S3_ENDPOINT", "https://s3.ap-south-1.amazonaws.com"), S3Region: env("S3_REGION", "ap-south-1"),
		S3AccessKey: os.Getenv("S3_ACCESS_KEY"), S3SecretKey: os.Getenv("S3_SECRET_KEY"),
		UploadsBucket: os.Getenv("S3_UPLOADS_BUCKET"), ContentBucket: os.Getenv("S3_CONTENT_BUCKET"),
		ClamdAddress: os.Getenv("CLAMD_ADDRESS"), Dir: env("WORKER_DIR", os.TempDir()),
		ForumURL:           strings.TrimRight(strings.TrimSpace(os.Getenv("FORUM_URL")), "/"),
		ForumCallbackToken: strings.TrimSpace(os.Getenv("FORUM_CALLBACK_TOKEN"))}
	if c.DatabaseURL == "" {
		return c, errors.New("DATABASE_URL is not set")
	}
	if c.ContentBucket != "" && (c.S3AccessKey == "" || c.S3SecretKey == "") {
		return c, errors.New("set S3_ACCESS_KEY and S3_SECRET_KEY when S3_CONTENT_BUCKET is set")
	}
	if c.ClamdAddress != "" && (c.ContentBucket == "" || c.UploadsBucket == "") {
		return c, errors.New("set S3_UPLOADS_BUCKET and S3_CONTENT_BUCKET when CLAMD_ADDRESS is set")
	}
	if c.ContentBucket != "" && c.ContentBucket == c.UploadsBucket {
		// The content bucket is read by the CDN, and an upload is not checked yet.
		return c, errors.New("S3_CONTENT_BUCKET must be another bucket than S3_UPLOADS_BUCKET")
	}
	if s := os.Getenv("WORKER_INTERVAL"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < time.Second || d > time.Hour {
			return c, errors.New("WORKER_INTERVAL must be a duration from 1s through 1h, such as 30s")
		}
		c.Interval = d
	}
	if (c.ForumURL == "") != (c.ForumCallbackToken == "") {
		return c, errors.New("set both FORUM_URL and FORUM_CALLBACK_TOKEN, or neither")
	}
	if u, err := url.Parse(c.ForumURL); c.ForumURL != "" && (err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https") {
		return c, errors.New("FORUM_URL must be an address such as http://forum:8090")
	}
	return c, nil
}
