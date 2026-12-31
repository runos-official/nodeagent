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
	// placeholderRe is the value in a help text: --token <TOKEN>.
	placeholderRe = regexp.MustCompile(`^<[A-Z][A-Z_]*>$`)
	bearerRe      = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]+`)
	pemKeyRe      = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)
	kubeadmRe     = regexp.MustCompile(`\b[a-z0-9]{6}\.[a-z0-9]{16}\b`)
	jwtRe         = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	hexKeyRe      = regexp.MustCompile(`\b(?:sha256:)?[0-9a-fA-F]{64}\b`)
	base64Re      = regexp.MustCompile(`[A-Za-z0-9+/]{40,}={0,2}`)
	// The token forms of RunOS.
	runosRe  = regexp.MustCompile(`\b(runos_[a-z]{2,12}_[A-Za-z0-9-]+)\.[A-Za-z0-9_-]{20,}`)
	prefixRe = regexp.MustCompile(`\b[a-z]{2,8}_[A-Za-z0-9_-]{43,}`)

	// A WireGuard public key and a SHA-256 sum have the same form as a private key
	// and a certificate key. Only the name right in front tells them apart.
	wgKeyRe    = regexp.MustCompile(`^[A-Za-z0-9+/]{43}=$`)
	sumRe      = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	pubNameRe  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])pub(?:lic)?[ _-]?key["'\\]*\s*[:=]?\s*["'\\]*$`)
	sumNameRe  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])(?:key_)?sha256["'\\]*\s*[:=]?\s*["'\\]*$`)
	secretWord = regexp.MustCompile(`(?i)pass|secret|token|credential|private|preshared`)
)

// Mask replaces the secrets that text shows by name or by shape. It is for text
// that the agent itself makes or that a failed step needs to be understood. It
// can not know a value with an ordinary name and shape, so text of a request, a
// manifest or an answer never goes to the log, masked or not.
func Mask(text string) string {
	text = pemKeyRe.ReplaceAllString(text, masked)
	// Before the other rules: they can cut an address in the middle.
	text = maskUserInfo(text, masked)
	text = bearerRe.ReplaceAllString(text, "${1} "+masked)
	text = assignRe.ReplaceAllStringFunc(text, func(m string) string {
		part := assignRe.FindStringSubmatch(m)
		if len(part) != 3 || placeholderRe.MatchString(part[2]) {
			return m
		}
		return part[1] + masked
	})
	text = jwtRe.ReplaceAllString(text, masked)
	text = kubeadmRe.ReplaceAllString(text, masked)
	text = runosRe.ReplaceAllString(text, "${1}."+masked)
	text = prefixRe.ReplaceAllStringFunc(text, func(m string) string {
		if strings.ContainsAny(m, "0123456789") && strings.ToLower(m) != m {
			return masked
		}
		return m // a long name
	})
	text = maskShape(text, hexKeyRe, func(m string) bool {
		return !strings.HasPrefix(m, "sha256:") // a public digest
	})
	return maskShape(text, base64Re, func(m string) bool {
		// Anything else is a long path.
		return strings.HasSuffix(m, "=") || (strings.ContainsAny(m, "0123456789") &&
			strings.ToLower(m) != m && strings.ToUpper(m) != m)
	})
}

// MaskField is Mask for the value of a log field. The name of the field can show
// that the value is public.
func MaskField(name, value string) string {
	if isPublic(name, value) {
		return value
	}
	return Mask(value)
}

// maskShape masks each match of shape that is secret and has no public name in
// front.
func maskShape(text string, shape *regexp.Regexp, secret func(string) bool) string {
	var out strings.Builder
	last := 0
	for _, at := range shape.FindAllStringIndex(text, -1) {
		if m := text[at[0]:at[1]]; secret(m) && !isPublic(text[:at[0]], m) {
			out.WriteString(text[last:at[0]] + masked)
			last = at[1]
		}
	}
	return out.String() + text[last:]
}

// isPublic reports whether the text before value names it as a WireGuard public
// key or a SHA-256 sum. The sum of a short secret gives the secret away, so a word
// for a secret near the name keeps the mask.
func isPublic(before, value string) bool {
	const near = 60
	if len(before) > near {
		before = before[len(before)-near:]
	}
	if i := strings.LastIndexByte(before, '\n'); i >= 0 {
		before = before[i+1:]
	}
	switch {
	case wgKeyRe.MatchString(value):
		return pubNameRe.MatchString(before)
	case sumRe.MatchString(value):
		return sumNameRe.MatchString(before) && !secretWord.MatchString(before)
	}
	return false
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
		return slog.String(a.Key, MaskField(a.Key, v.String()))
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
		return Mask(guarded.LogText())
	}
	text := err.Error()
	var failed *url.Error
	if errors.As(err, &failed) {
		bare := &url.Error{Op: failed.Op, URL: bareURL(replaceUserInfo(failed.URL, "", true)), Err: failed.Err}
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
