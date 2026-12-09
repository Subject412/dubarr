// Package httpsec holds the process-wide HTTP hardening middleware: the
// response security headers sent by every handler.
//
// The headers are installed once around the root mux in cmd/dubarr, so the
// SPA, its static assets and /api/* share one policy. Merging them in a
// feature package would leave the SPA and the other API packages unprotected.
package httpsec

import (
	"net/http"
	"net/url"
	"strings"
)

// crossOriginBlockedBody is the 403 body returned by SameOriginOnly. It is a
// constant so the route tests and the SPA's error handling agree on the text.
const crossOriginBlockedBody = `{"error":"cross-origin request blocked"}`

// SameOriginOnly rejects a cross-site browser caller before the wrapped handler
// does any work. It is the CSRF defence for the two state-changing GETs that
// cannot become POST: the donor audio <audio>/<video> src and the Sync Studio
// preview manifest (issue #489).
//
// The rules, in order:
//   - A request carrying Authorization is exempt. A browser cannot attach that
//     header cross-origin, and CSRF does not apply to a non-cookie credential.
//   - A present Sec-Fetch-Site must be "same-origin" or "none" (address bar).
//     "same-site" (a sibling subdomain) and "cross-site" are rejected.
//   - A present Origin must parse and its host must equal r.Host, port
//     included. Origin: null and a malformed value fail that test.
//   - Neither header present is allowed: curl and pre-2020 browsers cannot send
//     them, and SameSite=Strict on the session cookie is the primary defence.
//
// Referrer-Policy: no-referrer removes Referer as a fallback signal, which is
// why only these two headers are consulted.
func SameOriginOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" && !sameOriginRequest(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(crossOriginBlockedBody))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sameOriginRequest reports whether the browser-supplied fetch metadata proves
// the request came from this origin. Absent headers pass; see SameOriginOnly.
func sameOriginRequest(r *http.Request) bool {
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "", "same-origin", "none":
	default:
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

const (
	// headerCSP is the Content-Security-Policy response header.
	headerCSP = "Content-Security-Policy"
	// headerContentTypeOptions is the X-Content-Type-Options response header.
	headerContentTypeOptions = "X-Content-Type-Options"
	// headerFrameOptions is the X-Frame-Options response header.
	headerFrameOptions = "X-Frame-Options"
	// headerReferrerPolicy is the Referrer-Policy response header.
	headerReferrerPolicy = "Referrer-Policy"
	// headerPermissionsPolicy is the Permissions-Policy response header.
	headerPermissionsPolicy = "Permissions-Policy"
)

// cspScriptSHA256 pins the only inline script in the embedded index.html: the
// pre-paint theme bootstrap, whose text (as written by frontend/index.html) is
// hashed verbatim. TestCSPPinsInlineThemeScript recomputes this from web.FS, so
// editing the bootstrap fails CI instead of silently breaking dark/light boot.
//
// Do not add 'unsafe-inline' to script-src: the hash is the whole point, and
// the SPA ships no other inline script, eval or new Function.
const cspScriptSHA256 = "sha256-Y0nlXlZdBlTHs38Gvfe43i578AxwXWTLpsN9jtIkawo="

// contentSecurityPolicy is the policy applied to every response. It is strict
// because the SPA is same-origin and root-relative: all fetches, the module
// script, the stylesheet and the media previews resolve to 'self'. Inline
// React style props go through CSSOM and are not blocked by style-src.
//
// There is deliberately no upgrade-insecure-requests and no HSTS: plain-HTTP
// LAN installs are supported. blob: is allowed for media because the Sync
// Studio preview builds object URLs; frame-ancestors stays 'self' while
// X-Frame-Options is the stricter DENY the issue asks for.
const contentSecurityPolicy = "default-src 'self'; " +
	"script-src 'self' '" + cspScriptSHA256 + "'; " +
	"style-src 'self'; " +
	"img-src 'self' data: blob:; " +
	"media-src 'self' blob:; " +
	"connect-src 'self'; " +
	"frame-ancestors 'self'; " +
	"frame-src 'none'; " +
	"object-src 'none'; " +
	"base-uri 'none'; " +
	"form-action 'self'"

// permissionsPolicy disables the browser features the SPA does not use.
const permissionsPolicy = "camera=(), microphone=(), geolocation=(), payment=(), " +
	"usb=(), serial=(), hid=(), bluetooth=()"

// SecurityHeaders sets the hardening headers on every response before the
// wrapped handler runs, so they also ride error and 404 responses. Call it
// once, around the root mux.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set(headerCSP, contentSecurityPolicy)
		h.Set(headerContentTypeOptions, "nosniff")
		h.Set(headerFrameOptions, "DENY")
		h.Set(headerReferrerPolicy, "no-referrer")
		h.Set(headerPermissionsPolicy, permissionsPolicy)
		next.ServeHTTP(w, r)
	})
}
