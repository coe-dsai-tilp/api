package runs

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ForumNoteClient sends internal staff notes to the forum service when a Run
// is rejected. It uses a short timeout and refuses redirects.
type ForumNoteClient struct {
	BaseURL string
	Token   string
	Timeout time.Duration
	Client  *http.Client
}

// ForumNoteRequest is the JSON body sent to POST /forum/api/v1/internal/notes.
type ForumNoteRequest struct {
	Run      string   `json:"run"`
	Author   string   `json:"author"`
	Audience []string `json:"audience"`
	Title    string   `json:"title"`
	Body     string   `json:"body"`
}

// NewForumNoteClient constructs a client for the forum service's internal notes API.
func NewForumNoteClient(baseURL, token string) *ForumNoteClient {
	return &ForumNoteClient{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		Token:   strings.TrimSpace(token),
		Timeout: 3 * time.Second,
		Client: &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// SendRejectionNote posts a staff_note to the forum service with a fresh UUID Idempotency-Key.
func (c *ForumNoteClient) SendRejectionNote(ctx context.Context, note ForumNoteRequest) error {
	if c == nil || c.BaseURL == "" || c.Token == "" {
		return nil
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	body, err := json.Marshal(note)
	if err != nil {
		return err
	}
	key, err := randomUUIDv4()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, c.BaseURL+"/forum/api/v1/internal/notes", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Idempotency-Key", key)

	client := c.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("forum internal notes returned %d", resp.StatusCode)
	}
	return nil
}

func randomUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
