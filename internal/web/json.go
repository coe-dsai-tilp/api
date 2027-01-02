package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxBodyBytes caps JSON request bodies. Uploads use their own path.
const MaxBodyBytes = 1 << 20

// WriteJSON writes v with the status code.
func WriteJSON(w http.ResponseWriter, status int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, err = w.Write(append(b, '\n'))
	return err
}

// Media types the API takes (api.md section 1, Base and format).
const (
	MediaJSON       = "application/json"
	MediaMergePatch = "application/merge-patch+json"
)

// ReadBody reads a JSON body of one of the allowed media types. It returns
// the raw bytes too, for merge patches and idempotency hashing.
//
// An empty body is allowed when emptyOK is true; dst is then left alone.
func ReadBody(r *http.Request, dst any, emptyOK bool, media ...string) ([]byte, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, MaxBodyBytes))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, Problem(MalformedRequest, "The body is too large.")
		}
		return nil, Problem(MalformedRequest, "The body could not be read.")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if emptyOK {
			return nil, nil
		}
		return nil, Problem(MalformedRequest, "A JSON body is required.")
	}

	ct := r.Header.Get("Content-Type")
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return nil, Problem(UnsupportedMediaType, fmt.Sprintf("Send Content-Type %s.", strings.Join(media, " or ")))
	}
	ok := false
	for _, m := range media {
		if mt == m {
			ok = true
		}
	}
	if !ok {
		return nil, Problem(UnsupportedMediaType, fmt.Sprintf("Send Content-Type %s, not %s.", strings.Join(media, " or "), mt))
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var se *json.SyntaxError
		var te *json.UnmarshalTypeError
		switch {
		case errors.As(err, &se):
			return nil, Problem(MalformedRequest, "The body is not valid JSON.")
		case errors.As(err, &te):
			return nil, InvalidField("/"+strings.ReplaceAll(te.Field, ".", "/"), "Wrong type: expected %s.", te.Type)
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			name := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
			return nil, InvalidField("/"+name, "Unknown field.")
		default:
			// Our own UnmarshalJSON errors, such as a time with no offset.
			return nil, Invalid(FieldError{Pointer: "", Message: err.Error()})
		}
	}
	if dec.More() {
		return nil, Problem(MalformedRequest, "The body holds more than one JSON value.")
	}
	// Go replaces such text, but PostgreSQL refuses it in JSON that is stored as
	// it was sent.
	if !utf8.Valid(raw) {
		return nil, InvalidField("", "The body is not valid UTF-8.")
	}
	if loneSurrogate(raw) {
		return nil, InvalidField("", `The body holds half of a surrogate pair, such as "\\ud800", which is not a character.`)
	}
	if bytes.Contains(raw, []byte(`\u0000`)) {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, Problem(MalformedRequest, "The body is not valid JSON.")
		}
		if p, found := findZero("", v); found {
			return nil, InvalidField(p, noZero)
		}
	}
	return raw, nil
}

// loneSurrogate reports a \u escape in valid JSON that is half of a pair.
func loneSurrogate(raw []byte) bool {
	unit := func(i int) uint64 { // of the escape at i, or 0
		if i+6 > len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
			return 0
		}
		n, _ := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
		return n
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		switch n := unit(i); {
		case n >= 0xD800 && n < 0xDC00:
			if low := unit(i + 6); low < 0xDC00 || low > 0xDFFF {
				return true
			}
			i += 11
		case n >= 0xDC00 && n <= 0xDFFF:
			return true
		default:
			i++ // the escaped character, which may be a backslash
		}
	}
	return false
}

const noZero = "The zero character (U+0000) is not allowed."

// findZero returns the pointer of a text in v that holds a zero character.
// PostgreSQL cannot store one.
func findZero(at string, v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return at, strings.Contains(v, "\x00")
	case []any:
		for i, e := range v {
			if p, found := findZero(fmt.Sprintf("%s/%d", at, i), e); found {
				return p, true
			}
		}
	case map[string]any:
		for k, e := range v {
			if strings.Contains(k, "\x00") {
				return at, true
			}
			if p, found := findZero(at+"/"+k, e); found {
				return p, true
			}
		}
	}
	return "", false
}
