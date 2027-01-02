package forum

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coe-dsai-tilp/api/internal/web"
)

const (
	maxCoreResponse = 1 << 20
	maxLookupIDs    = 100
)

// CoreError is a safe, typed failure from the Core API. Details from Core are
// deliberately not forwarded to forum callers.
type CoreError struct {
	Status int
	Kind   string
}

func (e *CoreError) Error() string {
	return fmt.Sprintf("core returned %d (%s)", e.Status, e.Kind)
}

var (
	ErrCoreUnavailable     = errors.New("core unavailable")
	ErrCoreUnauthenticated = errors.New("core refused the caller token")
	ErrCoreUserErased      = errors.New("core user was erased")
	ErrCoreUserSuspended   = errors.New("core user is suspended")
)

// CoreClient is the narrow Core boundary used by the forum HTTP handlers.
// Production uses *Core; tests can supply a stub or httptest-backed *Core.
type CoreClient interface {
	Caller(ctx context.Context, token string, permissions []string) (Caller, []Grant, error)
	RunScope(ctx context.Context, run, requestID string) (RunScope, error)
	CheckRunVisible(ctx context.Context, token, run string) error
	LookupNames(ctx context.Context, ids []string) ([]UserName, error)
	SendNotice(ctx context.Context, idempotencyKey, userID, ref string) (Notice, error)
}

// Core is the forum's HTTP client for Core. User calls carry the caller's
// bearer token; service calls carry only the forum service credential.
//
// Core mounts user endpoints under /api/v1 (/users/me, /users/me/permissions,
// /users/lookup) and internal endpoints at the root (/internal/runs/{run}/scope,
// /internal/notices, /internal/permission-holders).
type Core struct {
	rootURL      string
	apiURL       string
	serviceToken string
	timeout      time.Duration
	client       *http.Client
}

// NewCore constructs a Core client with strict timeout and redirect refusal.
func NewCore(baseURL, serviceToken string, timeout time.Duration) *Core {
	root := strings.TrimRight(baseURL, "/")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &Core{
		rootURL:      root,
		apiURL:       root + "/api/v1",
		serviceToken: serviceToken,
		timeout:      timeout,
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// ServiceToken returns the configured outbound service credential.
// Callers must not log or forward this value to end users.
func (c *Core) ServiceToken() string { return c.serviceToken }

type Caller struct {
	ID          string
	DisplayName string
	Suspended   bool
	Onboarding  bool // on-boarding is not finished
}

type Grant struct {
	Permission string  `json:"permission"`
	ScopeType  string  `json:"scope_type"`
	ScopeID    *string `json:"scope_id"`
}

type RunScope struct {
	Run struct {
		ID    string `json:"id"`
		Short string `json:"short"`
		Name  string `json:"name"`
	} `json:"run"`
	Course struct {
		ID string `json:"id"`
	} `json:"course"`
	Org struct {
		ID string `json:"id"`
	} `json:"org"`
}

type UserName struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

type Notice struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
	ReadAt    string `json:"read_at"`
}

// Caller resolves the user and fresh permission set for a request. Permission
// snapshots are returned to the caller and must not be cached across requests.
func (c *Core) Caller(ctx context.Context, token string, permissions []string) (Caller, []Grant, error) {
	var user struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
		Status      string `json:"status"`
		Onboarding  struct {
			Finished *bool `json:"finished"`
		} `json:"onboarding"`
	}
	if err := c.get(ctx, c.apiURL+"/users/me", token, false, &user); err != nil {
		return Caller{}, nil, err
	}
	if user.ID == "" || !isUUID(user.ID) {
		return Caller{}, nil, fmt.Errorf("%w: missing or invalid user id", ErrCoreUnavailable)
	}
	if user.Status == "erased" {
		return Caller{}, nil, ErrCoreUserErased
	}
	if user.Onboarding.Finished == nil {
		return Caller{}, nil, fmt.Errorf("%w: missing on-boarding state", ErrCoreUnavailable)
	}
	name := strings.TrimSpace(user.DisplayName)
	if name == "" {
		name = "User"
	}
	if len([]rune(name)) > 64 {
		name = string([]rune(name)[:64])
	}

	var response struct {
		Items []struct {
			Permission string `json:"permission"`
			Scope      struct {
				Type string  `json:"type"`
				ID   *string `json:"id"`
			} `json:"scope"`
		} `json:"items"`
		Suspended bool `json:"suspended"`
	}
	path := c.apiURL + "/users/me/permissions?names=" + url.QueryEscape(strings.Join(permissions, ","))
	if err := c.get(ctx, path, token, false, &response); err != nil {
		return Caller{}, nil, err
	}
	out := make([]Grant, 0, len(response.Items))
	for _, item := range response.Items {
		if item.Permission == "" || item.Scope.Type == "" {
			return Caller{}, nil, fmt.Errorf("%w: invalid permission grant", ErrCoreUnavailable)
		}
		if item.Scope.Type != "platform" {
			if item.Scope.ID == nil || !isUUID(*item.Scope.ID) {
				return Caller{}, nil, fmt.Errorf("%w: invalid permission scope", ErrCoreUnavailable)
			}
		}
		out = append(out, Grant{Permission: item.Permission, ScopeType: item.Scope.Type, ScopeID: item.Scope.ID})
	}
	suspended := response.Suspended || user.Status == "suspended" || user.Status == "erasure_pending"
	if suspended {
		// Never trust permission grants returned alongside suspended=true.
		out = []Grant{}
	}
	return Caller{ID: strings.ToLower(user.ID), DisplayName: name, Suspended: suspended, Onboarding: !*user.Onboarding.Finished}, out, nil
}

// RunScope fetches the Run/Course/Org hierarchy from Core's root internal route.
func (c *Core) RunScope(ctx context.Context, run, requestID string) (RunScope, error) {
	var scope RunScope
	if run == "." || run == ".." { // these would change the path
		return RunScope{}, &CoreError{Status: http.StatusNotFound, Kind: "not-found"}
	}
	target := c.rootURL + "/internal/runs/" + url.PathEscape(run) + "/scope"
	if err := c.do(ctx, http.MethodGet, target, c.serviceToken, true, nil, nil, http.StatusOK, requestID, &scope); err != nil {
		return RunScope{}, err
	}
	if !isUUID(scope.Run.ID) || !isUUID(scope.Course.ID) || !isUUID(scope.Org.ID) {
		return RunScope{}, fmt.Errorf("%w: incomplete run scope", ErrCoreUnavailable)
	}
	return scope, nil
}

// CheckRunVisible asks Core for the Run with the caller's token. Core answers 404 for a
// Run that is not published, unless the caller is staff of it.
func (c *Core) CheckRunVisible(ctx context.Context, token, run string) error {
	return c.get(ctx, c.apiURL+"/runs/"+url.PathEscape(run), token, false, nil)
}

// LookupNames fetches display names only from Core using the forum service token.
// It batches requests to stay within Core's limit of 100 IDs per call.
func (c *Core) LookupNames(ctx context.Context, ids []string) ([]UserName, error) {
	seen := make(map[string]struct{}, len(ids))
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.ToLower(strings.TrimSpace(id))
		if !isUUID(id) {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		clean = append(clean, id)
	}
	if len(clean) == 0 {
		return []UserName{}, nil
	}
	out := make([]UserName, 0, len(clean))
	for start := 0; start < len(clean); start += maxLookupIDs {
		end := min(start+maxLookupIDs, len(clean))
		body, err := json.Marshal(map[string]any{"ids": clean[start:end]})
		if err != nil {
			return nil, err
		}
		var response struct {
			Items []UserName `json:"items"`
		}
		if err := c.do(ctx, http.MethodPost, c.apiURL+"/users/lookup", c.serviceToken, true, body, nil, http.StatusOK, "", &response); err != nil {
			return nil, err
		}
		out = append(out, response.Items...)
	}
	return out, nil
}

// SendNotice asks Core to create a Notice of kind "forum" for one User.
// Core requires a UUID Idempotency-Key and returns 201 Created.
func (c *Core) SendNotice(ctx context.Context, idempotencyKey, userID, ref string) (Notice, error) {
	if !isUUID(idempotencyKey) {
		return Notice{}, fmt.Errorf("%w: idempotency key must be a UUID", ErrCoreUnavailable)
	}
	if !isUUID(userID) || ref == "" || len(ref) > 200 {
		return Notice{}, fmt.Errorf("%w: invalid notice payload", ErrCoreUnavailable)
	}
	body, err := json.Marshal(map[string]string{
		"user": userID,
		"kind": "forum",
		"ref":  ref,
	})
	if err != nil {
		return Notice{}, err
	}
	headers := http.Header{"Idempotency-Key": {strings.ToLower(idempotencyKey)}}
	var out Notice
	if err := c.do(ctx, http.MethodPost, c.rootURL+"/internal/notices", c.serviceToken, true, body, headers, http.StatusCreated, "", &out); err != nil {
		return Notice{}, err
	}
	return out, nil
}

// PermissionHolders lists the active Users who hold this permission on this Run,
// Course or Org, or on the platform. A nil id is left out.
func (c *Core) PermissionHolders(ctx context.Context, permission string, runID, courseID, orgID *string) ([]string, error) {
	q := url.Values{"permission": {permission}}
	for name, id := range map[string]*string{"run": runID, "course": courseID, "org": orgID} {
		if id != nil {
			q.Set(name, *id)
		}
	}
	var out struct {
		Users *[]string `json:"users"`
	}
	if err := c.get(ctx, c.rootURL+"/internal/permission-holders?"+q.Encode(), c.serviceToken, true, &out); err != nil {
		return nil, err
	}
	if out.Users == nil {
		return nil, fmt.Errorf("%w: missing users list", ErrCoreUnavailable)
	}
	for _, id := range *out.Users {
		if !isUUID(id) {
			return nil, fmt.Errorf("%w: invalid user id", ErrCoreUnavailable)
		}
	}
	return *out.Users, nil
}

func (c *Core) get(ctx context.Context, fullURL, token string, service bool, dst any) error {
	return c.do(ctx, http.MethodGet, fullURL, token, service, nil, nil, http.StatusOK, "", dst)
}

func (c *Core) do(ctx context.Context, method, fullURL, token string, service bool, body []byte, extra http.Header, wantStatus int, requestID string, dst any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, reader)
	if err != nil {
		return fmt.Errorf("%w: request construction", ErrCoreUnavailable)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vs := range extra {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if requestID == "" {
		requestID = web.RequestID(ctx)
	}
	if requestID != "" {
		req.Header.Set("X-Request-Id", requestID)
	}
	response, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCoreUnavailable, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxCoreResponse+1))
	if err != nil || len(raw) > maxCoreResponse {
		return fmt.Errorf("%w: unusable response", ErrCoreUnavailable)
	}
	if response.StatusCode == wantStatus {
		if dst == nil {
			return nil
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			return fmt.Errorf("%w: empty response", ErrCoreUnavailable)
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			return fmt.Errorf("%w: malformed response", ErrCoreUnavailable)
		}
		return nil
	}
	var problem struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &problem)
	kind := ""
	if problem.Type != "" {
		kind = problem.Type[strings.LastIndex(problem.Type, "/")+1:]
	}
	if response.StatusCode == http.StatusNotFound && (kind == "not-found" || kind == "") {
		return &CoreError{Status: response.StatusCode, Kind: "not-found"}
	}
	if !service && response.StatusCode == http.StatusUnauthorized {
		return ErrCoreUnauthenticated
	}
	switch kind {
	case "user-erased":
		return ErrCoreUserErased
	case "user-suspended":
		return ErrCoreUserSuspended
	}
	if response.StatusCode == http.StatusGone {
		return ErrCoreUserErased
	}
	return fmt.Errorf("%w: %w", ErrCoreUnavailable, &CoreError{Status: response.StatusCode, Kind: kind})
}
