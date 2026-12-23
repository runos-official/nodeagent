package roslog

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
)

const masked = "[REDACTED]"

var (
	// assignRe matches secret-bearing assignments and flags by name:
	// PASSWORD=foo, MY_TOKEN='bar', certificateKey: "x", "password":"x",
	// --token foo. The name stays, so the text is still useful.
	assignRe = regexp.MustCompile(
		`(?i)((?:[A-Za-z_][A-Za-z0-9_]*)?(?:password|passwd|passphrase|secret|token|apikey|api_key|access_key|auth|credential|bearer|private_?key|certificate_?key|encryption_?key)[A-Za-z0-9_]*["']?\s*[=:]\s*` +
			`|--?(?:password|passwd|secret|token|apikey|api-key|api_key|auth|credential|bearer|certificate-key)(?:[= ])\s*)` +
			`("[^"]*"|'[^']*'|['"]?[^'"\s]+['"]?)`)
	bearerRe  = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]+`)
	userRe    = regexp.MustCompile(`(://[^/\s:@]*):[^/\s@]+@`)
	pemKeyRe  = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)
	kubeadmRe = regexp.MustCompile(`\b[a-z0-9]{6}\.[a-z0-9]{16}\b`)
	jwtRe     = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	hexKeyRe  = regexp.MustCompile(`\b(?:sha256:)?[0-9a-fA-F]{64}\b`)
	base64Re  = regexp.MustCompile(`[A-Za-z0-9+/]{40,}={0,2}`)
	// The token forms of RunOS.
	runosRe  = regexp.MustCompile(`\b(runos_[a-z]{2,12}_[A-Za-z0-9-]+)\.[A-Za-z0-9_-]{20,}`)
	prefixRe = regexp.MustCompile(`\b[a-z]{2,8}_[A-Za-z0-9_-]{43}`)
)

// Mask replaces the secrets that text shows by name or by shape. It is for text
// that the agent itself makes or that a failed step needs to be understood. It
// can not know a value with an ordinary name and shape, so text of a request, a
// manifest or an answer never goes to the log, masked or not.
func Mask(text string) string {
	text = pemKeyRe.ReplaceAllString(text, masked)
	text = bearerRe.ReplaceAllString(text, "${1} "+masked)
	text = assignRe.ReplaceAllString(text, "${1}"+masked)
	text = userRe.ReplaceAllString(text, "${1}:"+masked+"@")
	text = jwtRe.ReplaceAllString(text, masked)
	text = kubeadmRe.ReplaceAllString(text, masked)
	text = runosRe.ReplaceAllString(text, "${1}."+masked)
	text = prefixRe.ReplaceAllStringFunc(text, func(m string) string {
		if strings.ContainsAny(m, "0123456789") && strings.ToLower(m) != m {
			return masked
		}
		return m // a long name
	})
	text = hexKeyRe.ReplaceAllStringFunc(text, func(m string) string {
		if strings.HasPrefix(m, "sha256:") {
			return m // a public digest
		}
		return masked
	})
	return base64Re.ReplaceAllStringFunc(text, func(m string) string {
		if strings.HasSuffix(m, "=") || (strings.ContainsAny(m, "0123456789") &&
			strings.ToLower(m) != m && strings.ToUpper(m) != m) {
			return masked
		}
		return m // a long path
	})
}

// maskAttr masks every text in a log field. The stack of a panic stays as it is.
func maskAttr(a slog.Attr) (out slog.Attr) {
	defer func() {
		if recover() != nil { // a nil pointer behind an interface, for example
			out = slog.String(a.Key, "(a value that does not print)")
		}
	}()
	if a.Key == "stack" {
		return a
	}
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, Mask(v.String()))
	case slog.KindGroup:
		var fields []slog.Attr
		for _, field := range v.Group() {
			fields = append(fields, maskAttr(field))
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(fields...)}
	case slog.KindAny:
		var text string
		switch x := v.Any().(type) {
		case nil:
			return a
		case error:
			return slog.String(a.Key, errorText(x))
		case []string:
			text = strings.Join(x, " ") // a flag and its value can be two items
		default:
			b, err := json.Marshal(x)
			if err != nil {
				return slog.String(a.Key, "(a value that does not print)")
			}
			text = string(b)
		}
		if m := Mask(text); m != text {
			return slog.String(a.Key, m)
		}
	}
	return a
}

// errorText is the text of err for the log. An error whose full text can hold a
// secret gives its own LogText. The user, the query and a one-time token path of
// a URL are cut, and the rest goes through Mask, because an error can quote the
// output of a program. Many callers log a warning with a nil error.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	var guarded interface{ LogText() string }
	if errors.As(err, &guarded) {
		return guarded.LogText()
	}
	text := err.Error()
	var failed *url.Error
	if errors.As(err, &failed) {
		bare := &url.Error{Op: failed.Op, URL: bareURL(failed.URL), Err: failed.Err}
		text = strings.ReplaceAll(text, failed.Error(), bare.Error())
	}
	return Mask(text)
}

func bareURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(URL that does not parse)"
	}
	path := u.Path
	if strings.HasPrefix(path, "/t/") {
		path = "/t/" + masked // a template path is a one-time token
	}
	return u.Scheme + "://" + u.Host + path
}
