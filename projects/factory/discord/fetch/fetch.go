package fetch

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
	"golang.org/x/net/idna"
)

const (
	// MaxURL bounds a URL, in bytes.
	MaxURL = 2000
	// maxBody bounds what is read of a page, after decompression.
	maxBody = 2 << 20
	// MaxPDFBytes bounds a PDF.
	MaxPDFBytes = 10 << 20
	// maxRedirects bounds the redirects of one fetch.
	maxRedirects = 5
	// maxDials bounds the addresses that one connection tries.
	maxDials = 4
	// fetchTimeout bounds a whole fetch, redirects and body included.
	fetchTimeout = 15 * time.Second
	dialTimeout  = 5 * time.Second
)

const accept = "text/html, text/plain, text/markdown, application/json, application/xml;q=0.9"

// PDFMediaType is the media type of a PDF.
const PDFMediaType = "application/pdf"

// IsPDF reports whether data starts as a PDF does. No code of this package reads
// more of a PDF: that is the work of bosun-pdf (projects/factory/discord/pdf).
func IsPDF(data []byte) bool { return bytes.HasPrefix(data, []byte("%PDF-")) }

// The reasons of an Error.
const (
	ReasonBadURL       = "bad_url"
	ReasonBlocked      = "blocked_address"
	ReasonRedirect     = "bad_redirect"
	ReasonUnreachable  = "unreachable"
	ReasonTimeout      = "timeout"
	ReasonStatus       = "http_status"
	ReasonUnsupported  = "unsupported_type"
	ReasonUnreadable   = "unreadable"
	ReasonNoText       = "no_text"
	ReasonBusy         = "busy"
	ReasonTooLarge     = "too_large"
	ReasonNotPDF       = "not_pdf"
	reasonBadRequest   = "bad_request"
	reasonInternalFail = "failed"
)

// Error says with a fixed word why a page was not read. It holds no text of the
// page and no URL.
type Error struct {
	Reason string
	// Status is the HTTP status of the page, or 0.
	Status int
}

func (e *Error) Error() string { return "fetch: " + e.Reason }

// Page is the text of one web page, or a PDF. All of it is untrusted.
type Page struct {
	Title             string `json:"title"`
	Text              string `json:"text"`
	Truncated         bool   `json:"truncated"`
	HiddenStripped    int    `json:"hidden_stripped"`
	InvisibleStripped int    `json:"invisible_stripped"`
	// PDF is a whole PDF that nothing read. With it, the other fields are empty.
	PDF []byte `json:"-"`

	status, bytes int // For the log.
}

// textTypes are the media types that Fetch reads. True means HTML.
var textTypes = map[string]bool{
	"text/html": true, "application/xhtml+xml": true,
	"text/plain": false, "text/markdown": false, "text/csv": false, "application/json": false,
	"application/xml": false, "text/xml": false, "application/rss+xml": false, "application/atom+xml": false,
}

// privateNames are names that no public page has, or that belong to this homelab.
// A name under one of them is refused too.
var privateNames = []string{"localhost", "local", "internal", "svc", "cluster.local", "home.arpa", "jomcgi.dev", "jomcgi.app"}

// ValidatePublicURL checks that raw can be the address of a public web page. It
// returns the URL with a host in lowercase ASCII, without a default port and with
// a path. It resolves no name, so the fetcher checks each address again.
// invariant: HOME-2799-6
func ValidatePublicURL(raw string) (*url.URL, error) {
	bad := &Error{Reason: ReasonBadURL}
	if raw == "" || len(raw) > MaxURL {
		return nil, bad
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Opaque != "" || u.User != nil {
		return nil, bad
	}
	host := u.Hostname()
	if strings.IndexFunc(host, func(r rune) bool { return r >= utf8.RuneSelf }) >= 0 {
		// net/http maps such a name in the same way, so the checks below see the
		// name that it connects to.
		if host, err = idna.Lookup.ToASCII(host); err != nil {
			return nil, bad
		}
	}
	host = strings.ToLower(host)
	if !publicName(host) {
		return nil, bad
	}
	switch port := u.Port(); {
	case port == "" && !strings.HasSuffix(u.Host, ":"):
	case port == "" || port == "80" && u.Scheme == "http" || port == "443" && u.Scheme == "https":
	default:
		return nil, bad
	}
	u.Host, u.Path = host, cmp.Or(u.Path, "/")
	return u, nil
}

// publicName reports whether host is a DNS name with two labels or more that is
// not under one of privateNames. An IP address in any notation is none, because
// the last label of a public name is never a number.
func publicName(host string) bool {
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return false
		}
	}
	if last := labels[len(labels)-1]; last[0] >= '0' && last[0] <= '9' {
		return false
	}
	return !slices.ContainsFunc(privateNames, func(name string) bool {
		return host == name || strings.HasSuffix(host, "."+name)
	})
}

var (
	// globalIPv6 holds each IPv6 address that the internet routes. Outside it are
	// loopback, mapped and translated IPv4 addresses, ULA and link-local ones.
	globalIPv6 = netip.MustParsePrefix("2000::/3")
	// notPublic are the special ranges that netip does not know (the IANA
	// registries of special-purpose addresses). publicExceptCidrs in
	// projects/bosun/chart/values.yaml has the same ranges.
	notPublic = func() (out []netip.Prefix) {
		for _, cidr := range []string{
			"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24",
			"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
			// Protocol assignments with Teredo, documentation, and 6to4, which
			// holds an IPv4 address.
			"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
		} {
			out = append(out, netip.MustParsePrefix(cidr))
		}
		return out
	}()
)

// IsPublicIP reports whether ip is an address of the public internet.
// invariant: HOME-2799-6
func IsPublicIP(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	// IsGlobalUnicast is false for loopback, link-local, multicast, broadcast and
	// unspecified addresses, and IsPrivate is true for RFC 1918 and ULA.
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !globalIPv6.Contains(ip) {
		return false
	}
	return !slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(ip) })
}

// Fetcher reads public web pages. It sends no cookie and no credential.
type Fetcher struct {
	lookup func(ctx context.Context, host string) ([]net.IPAddr, error)
	dial   func(ctx context.Context, network, address string) (net.Conn, error)
	client *http.Client
	// parse lets one page into the HTML parser at a time, because a small page can
	// become a large tree. A buffered channel lets waiting callers honor ctx.Done().
	parseOnce sync.Once
	parse     chan struct{}
}

func (f *Fetcher) parseSlot() chan struct{} {
	f.parseOnce.Do(func() { f.parse = make(chan struct{}, 1) })
	return f.parse
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (cr ctxReader) Read(p []byte) (int, error) {
	if err := cr.ctx.Err(); err != nil {
		return 0, err
	}
	return cr.r.Read(p)
}

// New makes a Fetcher that uses the DNS servers of the pod.
func New() *Fetcher {
	// Go's own resolver reads no number as an address, as the C library does.
	resolver := &net.Resolver{PreferGo: true}
	f := &Fetcher{lookup: resolver.LookupIPAddr, dial: (&net.Dialer{Timeout: dialTimeout}).DialContext}
	f.client = &http.Client{
		CheckRedirect: checkRedirect,
		Transport: &http.Transport{
			Proxy:       nil, // A proxy would resolve the name again.
			DialContext: f.dialContext,
			// Each request checks its address again.
			DisableKeepAlives:      true,
			TLSHandshakeTimeout:    dialTimeout,
			ResponseHeaderTimeout:  10 * time.Second,
			MaxResponseHeaderBytes: 64 << 10,
		},
	}
	return f
}

// dialContext resolves the host once, checks each address and connects to an
// address that it checked, so a second DNS answer changes nothing. One address
// that is not public refuses the host. The TLS name stays the host.
// invariant: HOME-2799-6
func (f *Fetcher) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "80" && port != "443" || !publicName(host) {
		return nil, &Error{Reason: ReasonBlocked}
	}
	// The dot at the end keeps the search domains of the cluster out.
	found, err := f.lookup(ctx, host+".")
	if err != nil || len(found) == 0 {
		return nil, &Error{Reason: ReasonUnreachable}
	}
	var ips []netip.Addr
	for _, a := range found {
		ip, ok := netip.AddrFromSlice(a.IP)
		if !ok || a.Zone != "" || !IsPublicIP(ip) {
			return nil, &Error{Reason: ReasonBlocked}
		}
		ips = append(ips, ip.Unmap())
	}
	// IPv4 first: a pod can have no way out over IPv6.
	slices.SortStableFunc(ips, func(a, b netip.Addr) int { return cmp.Compare(a.BitLen(), b.BitLen()) })
	for _, ip := range ips[:min(len(ips), maxDials)] {
		conn, err := f.dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, &Error{Reason: ReasonUnreachable}
}

// checkRedirect lets a fetch follow at most maxRedirects redirects, each to a URL
// that could start a fetch, and never from HTTPS to HTTP.
// invariant: HOME-2799-6
func checkRedirect(req *http.Request, via []*http.Request) error {
	u, err := ValidatePublicURL(req.URL.String())
	if err != nil || len(via) > maxRedirects || via[len(via)-1].URL.Scheme == "https" && u.Scheme != "https" {
		return &Error{Reason: ReasonRedirect}
	}
	req.URL, req.Host = u, ""
	for _, name := range []string{"Referer", "Cookie", "Authorization"} {
		req.Header.Del(name)
	}
	return nil
}

// Fetch reads the page at link. Each error is an *Error. It opens no PDF: with
// allowPDF, it returns the bytes of one, and without it a PDF is ReasonUnsupported.
// invariant: HOME-2799-6
// invariant: HOME-2799-7
func (f *Fetcher) Fetch(ctx context.Context, link string, allowPDF bool) (Page, error) {
	u, err := ValidatePublicURL(link)
	if err != nil {
		return Page{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Page{}, &Error{Reason: ReasonBadURL}
	}
	req.Header.Set("Accept", accept)
	if allowPDF {
		req.Header.Set("Accept", accept+", "+PDFMediaType+";q=0.9")
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; BosunFetch/1.0)")
	resp, err := f.client.Do(req)
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return Page{}, callError(ctx, err)
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if status != http.StatusOK && status != http.StatusNonAuthoritativeInfo {
		return Page{}, &Error{ReasonStatus, status}
	}
	contentType := resp.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err == nil && mediaType == PDFMediaType && allowPDF {
		return readPDF(ctx, resp)
	}
	isHTML, known := textTypes[mediaType]
	if err != nil || !known {
		return Page{}, &Error{ReasonUnsupported, status}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		failed := callError(ctx, err)
		failed.Status = status
		return Page{}, failed
	}
	long := len(body) > maxBody
	body = decode(body[:min(len(body), maxBody)], long, contentType)

	var text SanitizeResult
	if isHTML {
		slot := f.parseSlot()
		select {
		case slot <- struct{}{}:
		case <-ctx.Done():
			return Page{}, &Error{ReasonTimeout, status}
		}
		type parsed struct {
			res SanitizeResult
			err error
		}
		done := make(chan parsed, 1)
		go func() {
			defer func() { <-slot }()
			res, perr := ExtractHTML(ctxReader{ctx: ctx, r: bytes.NewReader(body)}, DefaultMaxText)
			done <- parsed{res, perr}
		}()
		select {
		case got := <-done:
			if got.err != nil {
				if ctx.Err() != nil {
					return Page{}, &Error{ReasonTimeout, status}
				}
				return Page{}, &Error{ReasonUnreadable, status}
			}
			text = got.res
		case <-ctx.Done():
			return Page{}, &Error{ReasonTimeout, status}
		}
	} else {
		text = SanitizeText(string(body), DefaultMaxText)
	}
	if text.Text == "" {
		return Page{}, &Error{ReasonNoText, status}
	}
	return Page{
		Title: text.Title, Text: text.Text, Truncated: long || text.Truncated,
		HiddenStripped: text.HiddenElementsStripped, InvisibleStripped: text.InvisibleStripped,
		status: status, bytes: len(body),
	}, nil
}

// readPDF returns the body of resp when it is a whole PDF. Part of a PDF has no use,
// because the table of its contents is at its end.
func readPDF(ctx context.Context, resp *http.Response) (Page, error) {
	status := resp.StatusCode
	if resp.ContentLength > MaxPDFBytes {
		return Page{}, &Error{ReasonTooLarge, status}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxPDFBytes+1))
	switch {
	case err != nil:
		failed := callError(ctx, err)
		failed.Status = status
		return Page{}, failed
	case len(body) > MaxPDFBytes:
		return Page{}, &Error{ReasonTooLarge, status}
	case !IsPDF(body):
		return Page{}, &Error{ReasonNotPDF, status}
	}
	return Page{PDF: body, status: status, bytes: len(body)}, nil
}

// callError is the reason of a failed request. The error of net/http holds the URL.
func callError(ctx context.Context, err error) *Error {
	var own *Error
	var timeout net.Error
	switch {
	case errors.As(err, &own):
		return &Error{Reason: own.Reason}
	case ctx.Err() != nil, errors.As(err, &timeout) && timeout.Timeout():
		return &Error{Reason: ReasonTimeout}
	}
	return &Error{Reason: ReasonUnreachable}
}

// decode returns body in UTF-8. A body that is valid UTF-8 stays as it is, also
// when its page names another encoding.
func decode(body []byte, long bool, contentType string) []byte {
	whole := body
	if long { // The size limit can cut the last character.
		for range utf8.UTFMax - 1 {
			if r, size := utf8.DecodeLastRune(whole); r != utf8.RuneError || size != 1 {
				break
			}
			whole = whole[:len(whole)-1]
		}
	}
	if utf8.Valid(whole) {
		return whole
	}
	r, err := charset.NewReader(bytes.NewReader(body), contentType)
	if err != nil {
		return body
	}
	if decoded, err := io.ReadAll(r); err == nil {
		return decoded
	}
	return body
}
