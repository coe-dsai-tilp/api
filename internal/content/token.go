package content

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// StartTTL is how long a start URL works: about 30 seconds _(assumed)_.
const StartTTL = 30 * time.Second

// Start is what a start token names (api.md flow 3, step 1): the User, the
// Run, the revision, the item, an optional file path inside the item, and
// an expiry. It is signed, and not tracked for single use.
type Start struct {
	User   string `json:"u"`
	Run    string `json:"r"`
	RevNo  int    `json:"v"`
	ItemID string `json:"i"`
	Path   string `json:"p,omitempty"`
	Exp    int64  `json:"e"`
}

// Signer makes start tokens. The content host's reverse proxy checks them
// with the same secret, locally, with no API call.
type Signer struct {
	Secret []byte
	// BaseURL is the content host, for example https://content.example.
	BaseURL string
}

func (s Signer) mac(payload []byte) []byte {
	m := hmac.New(sha256.New, s.Secret)
	m.Write(payload)
	return m.Sum(nil)
}

// Token signs st.
func (s Signer) Token(st Start) string {
	payload, _ := json.Marshal(st)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(s.mac(payload))
}

// StartURL is the one-time start URL on the content host, and its expiry.
func (s Signer) StartURL(st Start, now time.Time) (string, time.Time) {
	exp := now.Add(StartTTL)
	st.Exp = exp.Unix()
	return strings.TrimRight(s.BaseURL, "/") + "/g/start?t=" + s.Token(st), exp
}

// ErrBadToken covers every reason to refuse a token.
var ErrBadToken = errors.New("bad start token")

// Verify checks a token and its expiry. For tests and for a content host
// written in Go.
func (s Signer) Verify(tok string, now time.Time) (*Start, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 2 {
		return nil, ErrBadToken
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	sig, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	if err1 != nil || err2 != nil || !hmac.Equal(sig, s.mac(payload)) {
		return nil, ErrBadToken
	}
	var st Start
	if json.Unmarshal(payload, &st) != nil || now.Unix() > st.Exp {
		return nil, ErrBadToken
	}
	return &st, nil
}
