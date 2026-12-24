package conformance_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// requestGen drives every operation of the contract with requests made from
// its schemas: allowed values most of the time, and now and then a bound, a
// wrong type, a text in another form or a value of another list, sent by
// callers of different rights to a fleet whose agents answer now and then.
type requestGen struct {
	t       *testing.T
	h       *harness
	r       *rand.Rand
	db      *sql.DB
	pool    map[string][]string // ids by path parameter name
	etags   map[string]string   // path -> etag as last seen
	cursors []string
	gave    map[string]string // cursor -> the operation that gave it
	callers []genCaller
	ops     []genOp
	bodies  map[string][]string // operation -> bodies that were accepted
	seenBad map[string]int      // what was found -> how often; the first four are told
	status  map[string]map[int]int
	hidden  map[string][]string // cluster id -> strings that name it or its parts
	n       int
	asked   int                       // hidden against absent
	epoch   map[string]int64          // of each cluster's agent
	mood    map[string]string         // cluster -> what its intent is kept as
	warn    map[string][]any          // cluster -> warnings the last refused apply request named
	why     map[string]map[string]int // operation -> refusals in words
	clean   bool                      // this request only takes values the contract allows
}

type genCaller struct {
	name string
	cred *credential
	sees func(clusterID string) bool
}

type genOp struct {
	id, method, path string
	op               *openapi3.Operation
	item             *openapi3.PathItem
}

type genRequest struct {
	op     genOp
	path   string
	query  string
	body   string
	header [][2]string
	params map[string]string
}

type genResponse struct {
	status int
	header http.Header
	body   []byte
}

func (f *requestGen) pick(s ...string) string { return s[f.r.Intn(len(s))] }
func (f *requestGen) p(x float64) bool        { return f.r.Float64() < x }

func (f *requestGen) bad(kind, format string, args ...any) {
	key := kind
	f.seenBad[key]++
	if f.seenBad[key] <= 4 {
		msg := fmt.Sprintf(format, args...)
		if len(msg) > 2600 {
			msg = msg[:2600] + "..."
		}
		f.t.Errorf("[%d] %s: %s", f.n, kind, msg)
	}
}

func (f *requestGen) send(c genCaller, q genRequest) genResponse {
	u := q.path
	if q.query != "" {
		u += "?" + q.query
	}
	var rd io.Reader
	if q.body != "" {
		rd = strings.NewReader(q.body)
	}
	req := httptest.NewRequest(q.op.method, "http://minosd.example.test/", rd)
	pu, err := url.ParseRequestURI(u)
	if err != nil {
		return genResponse{}
	}
	req.URL.Path, req.URL.RawPath, req.URL.RawQuery, req.RequestURI = pu.Path, pu.RawPath, pu.RawQuery, u
	if q.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, h := range q.header {
		req.Header.Add(h[0], h[1])
	}
	if c.cred != nil {
		if c.cred.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+c.cred.bearer)
		} else {
			req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: c.cred.cookie})
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("Origin", testPublicURL)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	w := httptest.NewRecorder()
	f.h.hub.api.Handler.ServeHTTP(w, req.WithContext(ctx))
	return genResponse{w.Code, w.Header(), w.Body.Bytes()}
}

func (q genRequest) String() string {
	return fmt.Sprintf("%s %s?%s\n  headers %q\n  body %s", q.op.method, q.path, q.query, q.header, cutText(q.body, 700))
}

func cutText(s string, n int) string {
	if len(s) > n {
		return s[:n] + fmt.Sprintf("...(%d bytes)", len(s))
	}
	return s
}

var genStrings = []string{"", " ", "a", "ä", "Ä", "ß", "ς", "Σ", "\u212a", "İ", "ı", "e\u0301", "é", "\u202e", "\u0000", "\u2028", "\ufffd", "\U0001F600", "'", "\"", "\\", "%", "%00", "../..", "a,b", "a=b", "a=b,c", "=", ",", "null", "-1", "0", "true", "<script>", "&&&&", "\t", "\n", "a\nb", "\ufeff", "\x7f", "x y z"}

var genTimes = []string{"0000-01-01T00:00:00Z", "0000-01-01T00:00:00+23:59", "0001-01-01T00:00:00Z", "1969-12-31T23:59:59.999999Z", "1970-01-01T00:00:00Z", "2026-12-22T00:00:00Z",
	"2026-12-22T00:00:00.123456789Z", "9999-12-31T23:59:59.999999999Z", "9999-12-31T23:59:59-23:59", "2026-12-22T00:00:00+24:00", "2026-12-22T00:00:00-23:60", "2026-12-22T00:00:00+99:99",
	"2026-02-30T00:00:00Z", "2026-12-22T23:59:60Z", "2026-12-22t00:00:00z", "2026-12-22 00:00:00Z", "2026-12-22", "2026-12-22T00:00:00", "2026-12-22T00:00:00.Z"}

var genTexts = []string{
	intentV1, intentV2,
	"machine:\n  sysctls:\n    net.core.somaxconn: \"1\"\n",
	"machine:\n  nodeLabels:\n    team: a\n---\napiVersion: v1alpha1\nkind: HostnameConfig\nhostname: x\n",
	"machine:\n  sysctls: {a: &x \"1\", b: *x}\n", "machine: &a [*a]\n", "a: &a {b: *a}\n", "{}", "[]", "null", "---\n---\n", "machine:\n", "machine: []\n", "x", "- a\n- b\n",
	"machine:\n  token: abc\n", "cluster:\n  ca:\n    key: LS0tLS1CRUdJTiBSU0EgUFJJVkFURSBLRVktLS0tLQo=\n", "machine:\n  type: controlplane\n",
	"machine:\n  sysctls:\n    a: \"1\"\n    a: \"2\"\n", "machine: !!binary aGk=\n", "? {a: b}\n: c\n", "machine:\n  certSANs: [a, b, a]\n", "\ufeffmachine: {}\n", "machine:\n\tx: 1\n",
	"apiVersion: v1alpha1\nkind: HostnameConfig\nhostname: x\n$patch: delete\n", "machine:\n  network:\n    $patch: delete\n", "machine: {network: {hostname: \"\\ud800\"}}\n", "# only a comment\n",
	"apiVersion: v1alpha1\nkind: NoSuchKind\nname: x\n", "machine:\n  network:\n    interfaces:\n      - deviceSelector: {busPath: \"0*\"}\n        dhcp: true\n", "<<: {a: 1}\nmachine: {<<: *b}\n",
	"machine:\n  files:\n    - path: /var/x\n      op: create\n      permissions: 0o644\n      content: |\n        a\n", "machine: 1e999\n", "machine:\n  kubelet:\n    extraArgs:\n      v: 9\n",
	"machine:\n  kubelet:\n    image: ghcr.io/siderolabs/kubelet:v1.36.3\n",
	"machine:\n  nodeAnnotations:\n    \"" + strings.Repeat("a", 1100) + "\": x\n",
}

func (f *requestGen) str(name string, s *openapi3.Schema) string {
	if f.clean {
		for range 60 {
			f.clean = false
			v := f.str(name, s)
			f.clean = true
			if len(s.Enum) > 0 && !slices.Contains(s.Enum, any(v)) || s.VisitJSON(v, openapi3.EnableJSONSchema2020(), openapi3.EnableFormatValidation()) != nil {
				continue
			}
			if s.Format == "date-time" {
				if _, err := time.Parse(time.RFC3339, v); err != nil {
					continue
				}
			}
			return v
		}
	}
	if len(s.Enum) > 0 && f.p(.95) {
		v, _ := s.Enum[f.r.Intn(len(s.Enum))].(string)
		return v
	}
	if s.Format == "date-time" {
		if f.p(.5) {
			return time.Now().UTC().Add(time.Duration(f.r.Intn(80000)) * time.Second).Format(time.RFC3339Nano)
		}
		return f.pick(genTimes...)
	}
	low := strings.ToLower(name)
	if ids := f.pool[f.kindOf(name)]; len(ids) > 0 && f.p(.93) {
		return f.pick(ids...)
	}
	switch {
	case strings.Contains(low, "patches") || low == "text":
		return f.pick(genTexts...)
	case low == "toversion" || low == "talosversion":
		return f.pick("v1.14.7", "v1.14.6", "v1.13.12", "v1.36.3", "v1.35.2", "1.14.7", "v1.14", "v1.15.0-alpha.1", "v999999999999999999999.1.1", "v1.14.7+x", "v1.14.7\n")
	case low == "taloslines" || low == "contract" || low == "line":
		return f.pick("1.14", "1.13", "1.12", "999.999", "1.14.1", "0.0", "001.014")
	case low == "name" && f.p(.6):
		return "c" + strconv.Itoa(f.r.Intn(60))
	case low == "document":
		return f.pick("v1alpha1", "HostnameConfig", "", "KubeletConfig", "LinkConfig/eth0", "NoSuch", "v1alpha1/x")
	case low == "path" || low == "pathprefix":
		return f.pick("machine.sysctls", "machine.sysctls{=a.b}", "machine.sysctls.\"net.core.somaxconn\"", "machine", "machine.certSANs[0]", "machine.certSANs[99999999999999999999]", "machine.certSANs[-1]",
			".", "..", "a..b", "machine.", "[", "]", "{=", "{=}", "machine.nodeLabels{=team}", "cluster.yaml", "a/../b.yaml", "/etc/x", "a.yaml", "machine.type", "machine.token", "\"", strings.Repeat("a.", 250))
	case low == "schematic":
		return strings.Repeat("ce", 32)
	case low == "workersatonce":
		return f.pick("1", "50", "50%", "1%", "51", "0")
	case low == "deletepods" || low == "poduid":
		return "11111111-2222-3333-4444-555555555555"
	case low == "file":
		return f.pick("cluster.yaml", "a.yaml", "x/cluster.yaml", "../cluster.yaml")
	case low == "value":
		return f.pick("1", "true", "x", "1e3", "0x1F", "010", "~", "null", "1_000", "NaN", ".inf", "a: b", "- a", "#", "9223372036854775808", " x ", "a\nb", "yes", "-0")
	case low == "cursor" && len(f.cursors) > 0 && f.p(.8):
		c := f.pick(f.cursors...)
		if f.p(.5) {
			return c
		}
		raw, _ := base64.RawURLEncoding.DecodeString(c)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if m == nil {
			return c
		}
		m[f.pick("k", "i", "s")] = f.pick("", "\x00", "zzzz", "0000-00-00", "9999-12-31T23:59:59.999999999Z", "-", "999999999999999999999999")
		b, _ := json.Marshal(m)
		return base64.RawURLEncoding.EncodeToString(b)
	case low == "serial" || low == "hostname":
		return f.pick("w-1", "cp-1", "W-1", "a", "10.5.0.2")
	case low == "address":
		return f.pick("10.5.0.4", "::1", "10.5.0.0/24", "fe80::1%eth0", "10.5.0.04", "::ffff:10.5.0.4")
	case low == "mac":
		return f.pick("aa:bb:cc:dd:ee:ff", "AA-BB-CC-DD-EE-FF", "aa:bb-cc:dd-ee:ff")
	}
	// The bounds.
	if s.MaxLength != nil && *s.MaxLength < 5000 && f.p(.2) {
		n := int(*s.MaxLength)
		if f.p(.3) {
			n++
		}
		return strings.Repeat(f.pick("a", "é", "\U0001F600", "&", "世"), max(n, 0))
	}
	if s.MinLength > 0 && f.p(.1) {
		return strings.Repeat("a", int(s.MinLength)-1)
	}
	if f.p(.45) {
		return f.pick(genStrings...)
	}
	return f.pick("a", "abc", "x1", "talos", "v1.14.7", "team") + strconv.Itoa(f.r.Intn(9))
}

// kindOf names the pool a parameter or a property draws ids from.
func (f *requestGen) kindOf(name string) string {
	switch name {
	case "clusterIds", "targetId":
		return "clusterId"
	case "machineIds", "addMachines":
		return "machineId"
	case "writerId":
		return "tokenId"
	case "applyRequestId", "configImport", "configImportId", "layerId", "clusterId", "machineId", "createdBy", "actorId", "subjectId":
		if name == "createdBy" || name == "actorId" || name == "subjectId" {
			return "userId"
		}
		if name == "configImport" {
			return "configImportId"
		}
		return name
	}
	return ""
}

func (f *requestGen) value(name string, ref *openapi3.SchemaRef, depth int) any {
	s := ref.Value
	if !f.clean && f.p(.03) { // a wrong type
		return []any{nil, true, 1.5, -1, "x", []any{}, map[string]any{}, json.Number("1e400"), json.Number("99999999999999999999"), []any{nil}, map[string]any{"a": nil}}[f.r.Intn(11)]
	}
	if len(s.OneOf) > 0 {
		return f.value(name, s.OneOf[f.r.Intn(len(s.OneOf))], depth)
	}
	switch {
	case s.Type.Is("object"):
		m := map[string]any{}
		for _, k := range sortedKeys(s.Properties) {
			req := slices.Contains(s.Required, k)
			if req && (f.clean || f.p(.97)) || !req && f.p(.45) {
				kk := k
				if name == "subject" && k == "id" {
					kk = "subjectId"
				}
				if name == "previewed" && k == "machineId" {
					kk = "machineId"
				}
				m[k] = f.value(kk, s.Properties[k], depth+1)
			}
		}
		if s.AdditionalProperties.Schema != nil {
			n := f.r.Intn(4)
			if s.MaxProps != nil && f.p(.05) {
				n = int(*s.MaxProps) + f.r.Intn(2)
			}
			for i := range n {
				k := f.pick("team", "env", "a.b", "a/b", "x-1")
				if !f.clean {
					k = f.pick("team", "env", "a/b", "a.b", "A", "x-1", "", "é", "a=b", "a,b", "-x", strings.Repeat("k", 253), strings.Repeat("k", 254), "a"+strconv.Itoa(i))
				}
				if n > 5 {
					k = "k" + strconv.Itoa(i)
				}
				m[k] = f.pick("core", "prod", "", "x", strings.Repeat("v", 63))
				if !f.clean && f.p(.1) {
					m[k] = "a b"
				}
			}
		}
		if !f.clean && f.p(.04) {
			m["unknown\u202e"] = 1
		}
		return m
	case s.Type.Is("array"):
		n := int(s.MinItems) + f.r.Intn(3)
		if s.MinItems == 0 && f.clean && f.p(.3) {
			n = 0
		}
		if s.MaxItems != nil && *s.MaxItems <= 1000 && f.p(.02) {
			n = int(*s.MaxItems)
			if !f.clean {
				n += f.r.Intn(2)
			}
		}
		out := make([]any, 0, n)
		for range n {
			out = append(out, f.value(name, s.Items, depth+1))
		}
		return out
	case s.Type.Is("boolean"):
		return f.p(.5)
	case s.Type.Is("integer"), s.Type.Is("number"):
		return f.num(name, s)
	}
	return f.str(name, s)
}

func (f *requestGen) num(name string, s *openapi3.Schema) json.Number {
	if name == "intentVersion" || name == "version" {
		if f.p(.9) {
			return json.Number(strconv.Itoa(1 + f.r.Intn(12)))
		}
	}
	if f.clean {
		lo, hi := int64(0), int64(1000)
		if s.Min != nil {
			lo = int64(*s.Min)
		}
		if s.Max != nil {
			hi = int64(*s.Max)
		}
		return json.Number(fmt.Sprint([]int64{lo, hi, lo + f.r.Int63n(hi-lo+1), lo + f.r.Int63n(min(hi-lo, 5)+1)}[f.r.Intn(4)]))
	}
	c := []string{"0", "1", "2", "3", "100", "2147483647", "9223372036854775807", "-1", "-2147483648", "2147483648", "9223372036854775808", "1.0", "1e2", "1.5", "-0", "1E400"}
	if s.Min != nil {
		c = append(c, fmt.Sprint(int64(*s.Min)), fmt.Sprint(int64(*s.Min)-1), fmt.Sprint(int64(*s.Min)+1))
	}
	if s.Max != nil {
		m := fmt.Sprint(int64(*s.Max))
		c = append(c, m, m, m, fmt.Sprint(int64(*s.Max)+1))
	}
	return json.Number(f.pick(c...))
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (f *requestGen) bodyText(q *genRequest) string {
	ref := q.op.op.RequestBody
	if ref == nil {
		if f.p(.02) {
			return f.pick("{}", "null", "x")
		}
		return ""
	}
	if !ref.Value.Required && f.p(.4) {
		return ""
	}
	if old := f.bodies[q.op.id]; len(old) > 0 && f.p(.35) {
		return f.pick(old...)
	}
	if t := genBodies[q.op.id]; t != nil && f.p(.45) {
		b, _ := json.Marshal(t(f, q))
		return string(b)
	}
	v := f.value("", ref.Value.Content["application/json"].Schema, 0)
	if m, ok := v.(map[string]any); ok && strings.HasSuffix(q.op.id, "ClusterDescription") && f.p(.7) {
		w := describedWrite()
		if f.p(.5) {
			t := *w.Files[0].Text
			t = strings.Replace(t, f.pick("hostname: w-1", "worker", "groups: [gpu]", "imported", "https://10.9.0.10:6443", "a.yaml", "v1.14.7", "rendered", "CZJ1234X"),
				f.pick("", "x", "[]", "{}", "null", "\"\"", "controlplane", "generated", "../x", "&a [*a]", "é", "1", "\n"), 1)
			w.Files[0].Text = &t
		}
		if f.p(.4) {
			w.Files[1+f.r.Intn(4)].Text = ptr(f.pick(genTexts...))
		}
		b, _ := json.Marshal(w)
		_ = json.Unmarshal(b, &m)
		v = m
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	text := string(b)
	if !f.clean && f.p(.15) {
		switch f.r.Intn(9) {
		case 0: // a key twice
			if strings.HasPrefix(text, "{\"") {
				if i := strings.Index(text, ":"); i > 0 {
					text = "{" + text[1:i] + ":" + f.pick("null", "1", "\"x\"", "true") + "," + text[1:]
				}
			}
		case 1:
			text += f.pick(" ", "{}", "x", "\x00", ",")
		case 2:
			text = "\ufeff" + text
		case 3:
			text = strings.Replace(text, "\":\"", "\":\"\\ud800", 1)
		case 4:
			text = strings.Replace(text, "\":\"", "\":\"\xff\xfe", 1)
		case 5:
			text = text[:f.r.Intn(len(text))]
		case 6:
			text = strings.Repeat("[", 20000)
		case 7: // another case of a key
			if len(text) > 3 && text[1] == '"' {
				text = "{\"" + strings.ToUpper(text[2:3]) + text[3:]
			}
		case 8:
			text = strings.Replace(text, "\":\"", "\":\"\\u0000", 1)
		}
	}
	return text
}

func (f *requestGen) request(o genOp) genRequest {
	q := genRequest{op: o, params: map[string]string{}}
	f.clean = f.p(.65)
	path := o.path
	var vals []string
	add := func(k, v string) { vals = append(vals, url.QueryEscape(k)+"="+url.QueryEscape(v)) }
	for _, set := range []openapi3.Parameters{o.item.Parameters, o.op.Parameters} {
		for _, pr := range set {
			p := pr.Value
			switch p.In {
			case "path":
				kind := p.Name
				if kind == "id" {
					seg := strings.Split(strings.Trim(o.path, "/"), "/")
					i := slices.Index(seg, "{id}")
					kind = map[string]string{"clusters": "clusterId", "machines": "machineId", "users": "userId", "tokens": "tokenId", "role-bindings": "roleBindingId", "operations": "operationId",
						"changes": "changeId", "audit-events": "auditId", "join-tokens": "joinTokenId", "attach-links": "attachLinkId", "config-imports": "configImportId", "apply-requests": "applyRequestId",
						"agent-updates": "agentUpdateId", "upgrade-requests": "upgradeRequestId", "upgrade-checks": "upgradeCheckId"}[seg[i-1]]
				}
				v := ""
				own := f.pool[kind+"@"+q.params["clusterId"]] // of the cluster of the path
				if kind == "clusterId" && strings.Contains(o.id, "AttachLink") && f.p(.8) {
					v = f.pick(f.pool[kind][4:7]...)
				} else if kind == "clusterId" && o.id != "deleteCluster" && f.p(.8) {
					v = f.pick(f.pool[kind][:4]...)
				} else if len(own) > 0 && f.p(.9) {
					v = f.pick(own[max(0, len(own)-4):]...)
				} else if ids := f.pool[kind]; len(ids) > 0 && f.p(.95) {
					v = f.pick(ids...)
				} else if p.Name == "version" {
					v = string(f.num("version", p.Schema.Value))
				} else {
					v = f.str(p.Name, p.Schema.Value)
				}
				if v == "" {
					v = "x"
				}
				q.params[p.Name] = v
				path = strings.Replace(path, "{"+p.Name+"}", url.PathEscape(v), 1)
			case "query":
				if !p.Required && !f.p(.3) {
					continue
				}
				n := 1
				s := p.Schema.Value
				el := p.Schema
				if s.Type.Is("array") {
					n, el = 1+f.r.Intn(3), s.Items
				}
				if !f.clean && f.p(.08) {
					n++
				}
				for range n {
					var v string
					if el.Value.Type.Is("string") {
						v = f.str(p.Name, el.Value)
					} else {
						b, _ := json.Marshal(f.value(p.Name, el, 0))
						v = string(b)
					}
					add(p.Name, v)
				}
			case "header":
				switch p.Name {
				case "If-Match":
					if p.Required && f.p(.98) || !p.Required && f.p(.5) {
						q.header = append(q.header, [2]string{"If-Match", ""}) // filled in below
					}
				case "Idempotency-Key":
					if f.p(.5) {
						q.header = append(q.header, [2]string{"Idempotency-Key", f.pick("k1", "k2", "k3", "", "é\xff", strings.Repeat("k", 255), strings.Repeat("k", 256), "a,b", "k"+strconv.Itoa(f.r.Intn(1e6)))})
					}
				default:
					if f.p(.3) {
						q.header = append(q.header, [2]string{p.Name, f.pick("x", "0", "-", "a-1")})
					}
				}
			}
		}
	}
	if !f.clean && f.p(.06) {
		vals = append(vals, f.pick("limit=1", "%zz", "a;b", "=", "pageSize", "sort=", "cursor=", "pageSize=1&pageSize=2", "sort=x&sort=y", "PageSize=1", "q=%ff%fe", "q=%00", "name=%ff"))
	}
	f.r.Shuffle(len(vals), func(i, j int) { vals[i], vals[j] = vals[j], vals[i] })
	q.path, q.query = path, strings.Join(vals, "&")
	for i := range q.header {
		if q.header[i][0] == "If-Match" {
			base := strings.TrimSuffix(strings.TrimSuffix(path, "/edits"), "/reverts")
			e := f.etags[base]
			q.header[i][1] = f.pick(e, e, e, e, e, e, "*", "W/"+e, `"x"`, `"x", `+e, "", "x", strings.Trim(e, `"`))
		}
	}
	q.body = f.bodyText(&q)
	return q
}

// genBodies makes bodies that fit the fleet: what the plain generator
// rarely hits.
var genBodies = map[string]func(f *requestGen, q *genRequest) any{
	"createApplyRequest": func(f *requestGen, q *genRequest) any {
		m := map[string]any{"intentVersion": f.versionOf(q)}
		if f.p(.8) {
			m["acknowledgedWarnings"] = f.warn[q.params["clusterId"]]
			if f.warn[q.params["clusterId"]] == nil {
				delete(m, "acknowledgedWarnings")
			}
		}
		if own := f.pool["machineId@"+q.params["clusterId"]]; len(own) > 0 && f.p(.4) {
			m["machineIds"] = own[:1+f.r.Intn(len(own))]
		}
		if f.p(.3) {
			m["workersAtOnce"] = f.pick("1", "50%", "3")
		}
		return m
	},
	"createUpgradeRequest": func(f *requestGen, q *genRequest) any {
		m := map[string]any{"kind": "talos", "toVersion": f.pick("v1.14.7", "v1.14.7", "v1.14.6", "v1.13.12"), "allowTwoControlPlanes": true}
		if f.p(.4) {
			m = map[string]any{"kind": "kubernetes", "toVersion": f.pick("v1.35.2", "v1.36.3", "v1.35.3", "v1.36.0")}
		}
		for _, k := range []string{"pauseAfterEachStep", "pauseAfterFirstWorker", "drain", "allowPreRelease"} {
			if f.p(.3) {
				m[k] = f.p(.6)
			}
		}
		if own := f.pool["machineId@"+q.params["clusterId"]]; len(own) > 0 && f.p(.3) {
			m["machineIds"] = own[:1+f.r.Intn(len(own))]
		}
		if f.p(.2) {
			m["acceptedFindings"] = []string{f.pick("flag/kubelet/cadvisor-port", "api//workloads.v1alpha2.scheduling.k8s.io", "flag/kubelet", "x")}
		}
		if f.p(.2) {
			m["bootstrapManifests"] = f.pick("sync", "leave")
		}
		return m
	},
	"createUpgradeCheck": func(f *requestGen, q *genRequest) any {
		m := map[string]any{"kind": "kubernetes", "toVersion": f.pick("v1.35.2", "v1.36.3", "v1.35.3", "v1.36.0")}
		if f.p(.4) {
			m = map[string]any{"kind": "talos", "toVersion": f.pick("v1.14.7", "v1.14.6", "v1.13.12", "v1.15.0-beta.0")}
		}
		if f.p(.3) {
			m["allowPreRelease"] = f.p(.6)
		}
		if own := f.pool["machineId@"+q.params["clusterId"]]; len(own) > 0 && f.p(.3) {
			m["machineIds"] = own[:1+f.r.Intn(len(own))]
		}
		return m
	},
	"createClusterDescription":  func(f *requestGen, q *genRequest) any { return f.description() },
	"checkClusterDescription":   func(f *requestGen, q *genRequest) any { return f.description() },
	"replaceClusterDescription": func(f *requestGen, q *genRequest) any { return f.description() },
	"createRoleBinding":         func(f *requestGen, q *genRequest) any { return f.grant(true) },
	"replaceRoleBinding":        func(f *requestGen, q *genRequest) any { return f.grant(false) },
	"createToken": func(f *requestGen, q *genRequest) any {
		m := f.grant(false)
		delete(m, "clusterLabels")
		if m["scope"] == "labels" {
			m["scope"] = "fleet"
		}
		m["description"], m["expiresAt"] = f.pick("d", "", "é", "x y"), time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)
		return m
	},
	"createUser": func(f *requestGen, q *genRequest) any {
		return map[string]any{"issuer": f.pick(testIssuer, "https://other.example", "x"), "subject": f.pick("s", "é", "&", "\u202e") + strconv.Itoa(f.r.Intn(500)), "disabled": f.p(.3), "displayName": f.pick(genStrings...)}
	},
	"createJoinToken": func(f *requestGen, q *genRequest) any {
		return map[string]any{"expiresAt": time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano)}
	},
	"createIntentLayer":  func(f *requestGen, q *genRequest) any { return f.layer(q) },
	"replaceIntentLayer": func(f *requestGen, q *genRequest) any { return f.layer(q) },
	"createClusterIntent": func(f *requestGen, q *genRequest) any {
		return map[string]any{"patches": f.pick(genTexts[:3]...)}
	},
	"replaceClusterIntent": func(f *requestGen, q *genRequest) any {
		return map[string]any{"patches": f.pick(genTexts[:4]...)}
	},
	"validateIntentText": func(f *requestGen, q *genRequest) any {
		return map[string]any{"patches": f.pick(genTexts...), "talosLines": []string{f.pick("1.13", "1.14")}}
	},
	"editClusterIntent": func(f *requestGen, q *genRequest) any { return f.edits() },
	"editIntentLayer":   func(f *requestGen, q *genRequest) any { return f.edits() },
	"saveConfigImport": func(f *requestGen, q *genRequest) any {
		return map[string]any{"intentVersion": f.versionOf(q), "form": f.pick("whole", "settings")}
	},
	"resolveConfigImport":        func(f *requestGen, q *genRequest) any { return f.resolution(q) },
	"planConfigImportResolution": func(f *requestGen, q *genRequest) any { return f.resolution(q) },
	"revertClusterIntent": func(f *requestGen, q *genRequest) any {
		id := "ar-x"
		if own := f.pool["applyRequestId@"+q.params["clusterId"]]; len(own) > 0 {
			id = f.pick(own...)
		}
		return map[string]any{"applyRequestId": id, "dryRun": f.p(.5)}
	},
	"replaceClusterLead": func(f *requestGen, q *genRequest) any {
		m := map[string]any{"by": "external", "source": f.pick("git", "é"), "writerId": f.pick(f.pool["tokenId"]...)}
		if f.p(.5) {
			m = map[string]any{"by": "hub"}
		}
		return m
	},
}

func (f *requestGen) description() any {
	if f.p(.5) {
		return describedWrite()
	}
	return aDescription(f.pick("1", "2", "é", "1.10", "0x1"))
}

func (f *requestGen) resolution(q *genRequest) any {
	own := f.pool["machineId@"+q.params["clusterId"]]
	if len(own) == 0 {
		own = []string{"mc-x"}
	}
	return map[string]any{"intentVersion": f.versionOf(q), "addMachines": own[:1+f.r.Intn(len(own))]}
}

func (f *requestGen) edits() any {
	return map[string]any{"edits": []any{map[string]any{"document": "v1alpha1", "path": f.pick("machine.sysctls{=net.ipv4.ip_forward}", "machine.sysctls{=a}", "machine.certSANs[0]", "machine.certSANs[1]", "machine.nodeLabels{=team}",
		"machine.kubelet.extraArgs{=v}", "machine.sysctls", "machine.features.rbac"), "value": f.pick("1", "x", "true", "null", "~", "a: b", " x", "a\nb", "010", "1.10", "é", "", "#x", "- a", "\u2028", "\U0001F600"), "type": f.pick("string", "string", "number", "bool")}}}
}

func (f *requestGen) layer(q *genRequest) any {
	t := map[string]any{"kind": "role", "role": f.pick("worker", "controlplane")}
	switch f.r.Intn(4) {
	case 0:
		t = map[string]any{"kind": "labels", "labels": map[string]any{f.pick("team", "a/b"): f.pick("x", "")}}
	case 1:
		if own := f.pool["machineId@"+q.params["clusterId"]]; len(own) > 0 {
			t = map[string]any{"kind": "machine", "machineId": f.pick(own...)}
		}
	case 2:
		t = map[string]any{"kind": "match", "match": map[string]any{f.pick("hostname", "address", "serial"): f.pick("w-1", "10.5.0.4", "cp-1")}}
	}
	return map[string]any{"target": t, "patches": f.pick(genTexts[:4]...), "position": f.r.Intn(3) - 1}
}

func (f *requestGen) grant(subject bool) map[string]any {
	m := map[string]any{"role": f.pick("viewer", "operator", "operator", "admin"), "scope": f.pick("fleet", "clusters", "labels"), "clusterIds": []string{}}
	switch m["scope"] {
	case "clusters":
		m["clusterIds"] = []string{f.pick(f.pool["clusterId"]...), f.pick(f.pool["clusterId"]...)}
	case "labels":
		m["clusterLabels"] = map[string]any{f.pick("team", "a.b"): f.pick("core", "", "prod")}
	}
	if subject {
		m["subject"] = map[string]any{"kind": "user", "id": f.pick(f.pool["userId"]...)}
		if f.p(.4) {
			m["subject"] = map[string]any{"kind": "group", "id": f.pick("g", "é", "a b", "&", "\u202e")}
		}
	}
	return m
}

// versionOf is the cluster's current intent version, most of the time.
func (f *requestGen) versionOf(q *genRequest) int64 {
	v := max(1, f.version(q.params["clusterId"]))
	if f.p(.1) {
		v += int64(f.r.Intn(3))
	}
	return v
}

func (f *requestGen) version(cl string) int64 {
	a := f.send(f.callers[0], genRequest{op: genOp{method: "GET"}, path: "/api/v1alpha1/clusters/" + url.PathEscape(cl) + "/intent"})
	var v struct{ Version int64 }
	_ = json.Unmarshal(a.body, &v)
	return v.Version
}

// keep brings one of the four clusters back to where requests can be made:
// with an intent, requests allowed, and a session of its agent.
func (f *requestGen) keep() {
	h, cl := f.h, f.pool["clusterId"][f.r.Intn(4)]
	at := "/api/v1alpha1/clusters/" + cl
	get := func(p string) (genResponse, map[string]any) {
		a := f.send(f.callers[0], genRequest{op: genOp{method: "GET"}, path: p})
		var v map[string]any
		_ = json.Unmarshal(a.body, &v)
		return a, v
	}
	if a, v := get(at); a.status == 200 && v["apply"] != "onRequest" {
		b, _ := json.Marshal(map[string]any{"name": v["name"], "description": v["description"], "labels": v["labels"], "apply": "onRequest"})
		b = bytes.ReplaceAll(bytes.ReplaceAll(b, []byte(`"description":null,`), nil), []byte(`"labels":null,`), nil)
		if r := f.send(f.callers[0], genRequest{op: genOp{method: "PUT"}, path: at, body: string(b), header: [][2]string{{"If-Match", "*"}}}); r.status != 200 {
			f.bad("keep", "%d %s %s", r.status, r.body, b)
		}
	}
	f.use(cl)
	for _, id := range f.pool["agentUpdateId@"+cl] {
		_ = h.srv.ReportAgentUpdate(id, "noRight")
	}
	if f.epoch[cl] == 0 || f.p(.3) {
		f.session(cl)
	}
	f.use(cl)
	do := func(method, p string, body any, header ...[2]string) (genResponse, map[string]any) {
		b := []byte(nil)
		if body != nil {
			b, _ = json.Marshal(body)
		}
		a := f.send(f.callers[0], genRequest{op: genOp{method: method}, path: at + p, body: string(b), header: header})
		var v map[string]any
		_ = json.Unmarshal(a.body, &v)
		return a, v
	}
	any1 := [2]string{"If-Match", "*"}
	if f.mood[cl] == "" || f.p(.12) {
		f.mood[cl] = f.pick("patches", "patches", "whole", "described", "none")
	}
	in, iv := get(at + "/intent")
	if f.mood[cl] != "described" {
		do("DELETE", "/description", nil)
	}
	if f.mood[cl] == "none" || in.status == 200 && f.mood[cl] != "whole" && iv["form"] == "whole" {
		do("DELETE", "/intent", nil, any1)
		in.status = 404
	}
	if id := f.pool["upgradeRequestId@"+cl]; len(id) > 0 && f.p(.7) {
		_ = h.srv.ReportUpgrade(id[len(id)-1], memory.UpgradePhaseEnded, server.UpgradeReasonCanceled, nil)
	}
	defer func() { f.compare(cl) }()
	switch f.mood[cl] {
	case "none":
		f.observe(cl)
		return
	case "described":
		if a, _ := do("POST", "/description", f.description()); a.status != 201 {
			f.whyNot("keep: describe", strconv.Itoa(a.status)+" "+string(a.body))
		}
		return
	case "patches":
		if in.status == 404 {
			do("POST", "/intent", map[string]any{"contract": "1.14", "patches": "machine:\n  sysctls:\n    a: \"1\"\n"})
		}
		if f.p(.4) {
			if a, v := do("POST", "/intent/layers", f.layer(&genRequest{params: map[string]string{"clusterId": cl}})); a.status == 201 {
				f.pool["layerId@"+cl] = append(f.pool["layerId@"+cl], v["id"].(string))
			}
		}
		if f.p(.6) { // two
			do("DELETE", "/intent", nil, any1)
			do("POST", "/intent", map[string]any{"contract": "1.14", "patches": "machine:\n  sysctls:\n    a: \"1\"\n"})
			// versions applied: the second can be reverted
			for range 2 {
				do("PUT", "/intent", map[string]any{"patches": fmt.Sprintf("machine:\n  sysctls:\n    a: \"%d\"\n    b%d: \"1\"\n", f.r.Intn(100), f.r.Intn(4))}, any1)
				if err := h.srv.CoverMachines(cl, "10.5.0.4"); err != nil {
					f.whyNot("keep: cover", err.Error())
				}
				body := map[string]any{"intentVersion": f.version(cl)}
				a, v := do("POST", "/apply-requests", body)
				if a.status == 409 && v["warnings"] != nil {
					body["acknowledgedWarnings"] = v["warnings"]
					a, v = do("POST", "/apply-requests", body)
				}
				if a.status != 201 {
					f.whyNot("keep: apply", strconv.Itoa(a.status)+" "+string(a.body))
					if own := f.pool["applyRequestId@"+cl]; len(own) > 0 {
						_ = h.srv.ReportApply(own[len(own)-1], server.ApplyDone, nil, []server.MachineApplyProgress{step("10.5.0.4", false, "confirmed", "")})
					}
					continue
				}
				id := v["id"].(string)
				f.pool["applyRequestId@"+cl] = append(f.pool["applyRequestId@"+cl], id)
				f.pool["applyRequestId"] = append(f.pool["applyRequestId"], id)
				if err := h.srv.ReportApply(id, server.ApplyDone, nil, []server.MachineApplyProgress{step("10.5.0.4", false, "confirmed", "")}); err != nil {
					f.whyNot("keep: applied", err.Error())
				}
			}
		}
		if f.p(.5) {
			return
		}
	}
	// An import, read; the older ones still open are read first.
	do("POST", "/config-imports", map[string]any{})
	_, v := get(at + "/config-imports")
	items, _ := v["items"].([]any)
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i].(map[string]any)
		id := it["id"].(string)
		m := f.pool["machineId@"+cl]
		if err := h.srv.ReadConfigImport(id, []intent.ImportMachine{importedMachine(m[0], "controlplane", "cp-1", f.pick("a", "c")), importedMachine(m[1], "controlplane", "cp-2", "a"),
			importedMachine(m[2], "worker", "w-1", f.pick("b", "d"))}, map[string]server.ConfigImportMachineReason{}); err == nil {
			f.pool["configImportId@"+cl] = []string{id}
			f.pool["configImportId"] = append(f.pool["configImportId"], id)
			if f.mood[cl] == "whole" && iv["form"] != "whole" {
				w := map[string]any{}
				if n := f.version(cl); n > 0 {
					w["intentVersion"] = n
				}
				a, s := do("POST", "/config-imports/"+id+"/save", w)
				f.whyNot("keep: import save", strconv.Itoa(a.status))
				if a.status == 201 {
					iv = s
				}
			}
		} else if it["state"] != "ready" {
			f.whyNot("keep: import read", err.Error())
		}
	}
}

// compare reports each machine's comparison with the current version.
func (f *requestGen) compare(cl string) {
	n := f.version(cl)
	if n == 0 {
		return
	}
	a := f.send(f.callers[0], genRequest{op: genOp{method: "GET"}, path: "/api/v1alpha1/clusters/" + cl + "/intent/paths", query: "pageSize=200"})
	var v struct {
		Items []struct{ Document, Path string }
	}
	_ = json.Unmarshal(a.body, &v)
	for _, m := range f.pool["machineId@"+cl] {
		es := []server.IntentPathResult{}
		for _, p := range v.Items {
			st := server.IntentMatches
			if f.p(.4) {
				st = server.IntentDiffers
			}
			es = append(es, server.IntentPathResult{Document: p.Document, Path: p.Path, State: st})
		}
		if len(es) == 0 && f.p(.5) {
			es = append(es, server.IntentPathResult{Document: "v1alpha1", Path: "machine.nodeLabels.team", State: server.IntentDiffers})
		}
		if err := f.h.srv.ReportIntent(m, server.IntentReport{Comparison: server.Current, IntentVersion: &n, TalosVersion: ptr("v1.14.5"), ReportedAt: ptr(time.Now()), Paths: es}); err != nil {
			f.whyNot("keep: compare", err.Error())
		}
	}
}

// session opens one session of a cluster's agent whose Hello says all that
// the manage agent of this release says.
func (f *requestGen) session(cl string) {
	ctx, h := context.Background(), f.h.hub
	now := time.Now().UTC()
	err := h.storedWrite(func(q store.Queries) (func(), error) {
		b, err := q.GetCurrentLinkBinding(ctx, cl)
		if errors.Is(err, store.ErrNotFound) {
			b.Binding = string(pki.NewBinding())
			if err = q.InsertLinkBinding(ctx, b.Binding, cl, store.Micros(now)); err == nil {
				_, err = q.ActivateLinkBinding(ctx, b.Binding)
			}
		}
		if err != nil {
			return nil, err
		}
		e, err := q.OpenLinkSession(ctx, cl, b.Binding, "s")
		if err != nil {
			return nil, err
		}
		f.epoch[cl] = e
		if _, err := q.SetClusterAgentIntentMatch(ctx, cl, e); err != nil {
			return nil, err
		}
		if _, err := q.SetClusterAgentIntentMembers(ctx, cl, e); err != nil {
			return nil, err
		}
		if _, err := h.applyLink().Mode(ctx, q, cl, true, true, e, e, now); err != nil {
			return nil, err
		}
		if _, err := h.updateLink().Hello(ctx, q, cl, e, true, "registry.example.test/minosd/minosd-agent-manage:v0.0.9@sha256:"+strings.Repeat("a", 64), e, now); err != nil {
			return nil, err
		}
		if _, err := h.upgradeLink().Hello(ctx, q, cl, e, true, true, true, true, true, true, now); err != nil {
			return nil, err
		}
		return h.importLink().Hello(ctx, q, cl, e, true, "allowed", true)
	})
	if err != nil {
		f.whyNot("keep: session", err.Error())
	}
	f.observe(cl)
}

// observe sends the cluster's report again.
func (f *requestGen) observe(cl string) {
	o := observation(cl, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	for j := range o.Machines {
		o.Machines[j].UID, o.Machines[j].Machine.Addresses = importAddresses[j], []string{importAddresses[j]}
		if f.p(.3) {
			o.Machines[j].Machine.Versions.Talos = f.pick("v1.14.5", "v1.13.12", "v1.14.7")
		}
	}
	if f.p(.7) {
		o.Changes = nil
	}
	if err := f.h.srv.Observe(cl, o); err != nil {
		f.whyNot("keep: observe", err.Error())
	}
}

func (f *requestGen) use(cl string) {
	h := f.h.hub
	h.importEpoch, h.upgradeEpoch, h.updateEpoch = f.epoch[cl], f.epoch[cl], f.epoch[cl]
}

func (f *requestGen) whyNot(op, why string) {
	if f.why[op] == nil {
		f.why[op] = map[string]int{}
	}
	f.why[op][cutText(why, 200)]++
}

// agent stands in for the agents: it takes open requests on, sometimes.
func (f *requestGen) agent() {
	h, cl := f.h, f.pool["clusterId"][f.r.Intn(4)]
	f.use(cl)
	last := func(k string) string {
		own := f.pool[k+"@"+cl]
		if len(own) == 0 {
			return ""
		}
		return own[len(own)-1]
	}
	if id := last("applyRequestId"); id != "" {
		st := server.MachineApplyState(f.pick("applying", "confirmed", "confirmed", "failed", "pending", "rolledBack"))
		_ = h.srv.ReportApply(id, server.ApplyRequestState(f.pick("sent", "running", "running", "done")), nil, []server.MachineApplyProgress{step("10.5.0.4", false, st, "")})
	}
	if id := last("upgradeRequestId"); id != "" {
		phase, reason := memory.UpgradePhase(f.pick("running", "running", "paused", "ended")), server.UpgradeRequestReason("")
		if phase == memory.UpgradePhaseEnded {
			reason = server.UpgradeRequestReason(f.pick("", "machineFailed", "drainBlocked"))
		}
		var rows []server.MachineUpgradeProgress
		a := f.send(f.callers[0], genRequest{op: genOp{method: "GET"}, path: "/api/v1alpha1/clusters/" + cl + "/upgrade-requests/" + id})
		var v struct{ MachineIds []string }
		_ = json.Unmarshal(a.body, &v)
		for i, m := range f.pool["machineId@"+cl] {
			if len(v.MachineIds) == 0 || slices.Contains(v.MachineIds, m) {
				rows = append(rows, server.MachineUpgradeProgress{Machine: importAddresses[i], ControlPlane: i < 2, State: server.MachineUpgradeState(f.pick("done", "installing", "pending", "draining", "checking"))})
			}
		}
		if err := h.srv.ReportUpgrade(id, phase, reason, rows); err != nil {
			f.whyNot("agent: upgrade", err.Error())
		}

	}
}

func (f *requestGen) check(c genCaller, q genRequest, a genResponse) {
	what := fmt.Sprintf("%s as %s -> %d %s\n%s", q.op.id, c.name, a.status, cutText(string(a.body), 600), q)
	if m := f.status[q.op.id]; m == nil {
		f.status[q.op.id] = map[int]int{a.status: 1}
	} else {
		m[a.status]++
	}
	if a.status == 0 {
		f.bad("not sent "+q.op.id, "%s", q)
		return
	}
	if a.status >= 400 && a.status != 401 && a.status != 403 {
		var p struct{ Detail string }
		_ = json.Unmarshal(a.body, &p)
		if f.why[q.op.id] == nil {
			f.why[q.op.id] = map[string]int{}
		}
		f.why[q.op.id][fmt.Sprintf("%d %s", a.status, cutText(p.Detail, 160))]++
	}
	if a.status >= 500 && !(q.op.id == "getUpgradeTargets" && a.status == 502) {
		f.bad("5xx "+q.op.id, "%s", what)
	}
	if a.status == http.StatusRequestEntityTooLarge || a.status == http.StatusMethodNotAllowed {
		return
	}
	req, _ := http.NewRequest(q.op.method, "http://x/", nil)
	route, params, err := f.route(q)
	if err != nil {
		f.bad("no route "+q.op.id, "%v: %s", err, what)
		return
	}
	in := &openapi3filter.ResponseValidationInput{RequestValidationInput: &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route},
		Status: a.status, Header: a.header, Body: io.NopCloser(bytes.NewReader(a.body)), Options: &openapi3filter.Options{IncludeResponseStatus: true}}
	if err := openapi3filter.ValidateResponse(context.Background(), in); err != nil {
		f.bad("contract "+q.op.id, "%v\n%s", cutText(err.Error(), 500), what)
	}
	for _, n := range undeclaredHeaders(q.op.op, a.status, a.header) {
		if !strings.HasPrefix(n, "Vary") {
			f.bad("header "+q.op.id, "%s: %s", n, what)
		}
	}
	if a.status < 300 {
		if q.op.op.RequestBody != nil && q.body != "" && (!json.Valid([]byte(q.body)) || !utf8.ValidString(q.body)) {
			f.bad("took a body it cannot keep "+q.op.id, "%s", what)
		}
		in, _ := url.ParseQuery(q.query)
		if from := f.gave[in.Get("cursor")]; from != "" && from != q.op.id {
			f.bad("took a cursor of another list "+q.op.id, "given by %s: %s", from, what)
		}
	}
	// What the caller may not see.
	if c.sees != nil {
		for id, names := range f.hidden {
			if c.sees(id) {
				continue
			}
			for _, s := range names {
				if bytes.Contains(a.body, []byte(s)) {
					f.bad("shows hidden "+q.op.id, "%q of %s: %s", s, id, what)
				}
			}
		}
	}
	// Harvest.
	if e := a.header.Get("ETag"); e != "" {
		f.etags[q.path] = e
		if loc := a.header.Get("Location"); loc != "" {
			f.etags[loc] = e
		}
	}
	var v map[string]any
	if json.Unmarshal(a.body, &v) == nil {
		if s, ok := v["nextCursor"].(string); ok && a.status == 200 {
			f.cursors, f.gave[s] = append(f.cursors, s), q.op.id
			if len(f.cursors) > 60 {
				f.cursors = f.cursors[1:]
			}
			if len(s) > 2048 {
				f.bad("cursor too long "+q.op.id, "%d bytes: %s", len(s), what)
			}
		}
		if a.status == 201 {
			if id, ok := v["id"].(string); ok {
				kind := map[string]string{"createCluster": "clusterId", "createUser": "userId", "createToken": "tokenId", "createRoleBinding": "roleBindingId", "createJoinToken": "joinTokenId",
					"createAttachLink": "attachLinkId", "createConfigImport": "configImportId", "createApplyRequest": "applyRequestId", "createAgentUpdate": "agentUpdateId",
					"createUpgradeRequest": "upgradeRequestId", "createUpgradeCheck": "upgradeCheckId", "createIntentLayer": "layerId"}[q.op.id]
				if kind != "" {
					f.pool[kind] = append(f.pool[kind], id)
					if cl := q.params["clusterId"]; cl != "" {
						f.pool[kind+"@"+cl] = append(f.pool[kind+"@"+cl], id)
					}
				}
			}
		}
	}
	if q.op.id == "createApplyRequest" && a.status == 409 {
		if w, ok := v["warnings"].([]any); ok {
			f.warn[q.params["clusterId"]] = w
		} else if len(f.warn) > 0 && strings.Contains(string(a.body), "warningsNotAcknowledged") {
			delete(f.warn, q.params["clusterId"])
		}
	}
	if a.status < 300 && q.body != "" {
		if b := f.bodies[q.op.id]; len(b) < 30 {
			f.bodies[q.op.id] = append(b, q.body)
		}
	}
}

func (f *requestGen) route(q genRequest) (*routers.Route, map[string]string, error) {
	req, err := http.NewRequest(q.op.method, "http://x"+q.path, nil)
	if err != nil {
		return nil, nil, err
	}
	return f.h.router.FindRoute(req)
}

// print is a digest of what the store holds, per table, without the audit
// log, the idempotency records and the times of last use.
func (f *requestGen) print() map[string]string {
	out := map[string]string{}
	rows, err := f.db.Query("SELECT name FROM sqlite_master WHERE type='table'")
	if err != nil {
		f.t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		names = append(names, n)
	}
	_ = rows.Close()
	for _, n := range names {
		switch n {
		case "audit_events", "sessions", "leases", "operations", "sqlite_sequence", "link_view_objects":
			continue
		}
		rs, err := f.db.Query("SELECT * FROM " + n)
		if err != nil {
			continue
		}
		cols, _ := rs.Columns()
		h := sha256.New()
		for rs.Next() {
			v := make([]any, len(cols))
			p := make([]any, len(cols))
			for i := range v {
				p[i] = &v[i]
			}
			_ = rs.Scan(p...)
			for i := range v {
				if cols[i] == "last_used_at" {
					v[i] = nil
				}
			}
			fmt.Fprintf(h, "%v|", v)
		}
		_ = rs.Close()
		out[n] = hex.EncodeToString(h.Sum(nil)[:8])
	}
	return out
}

func changedTables(a, b map[string]string) []string {
	var out []string
	for k := range b {
		if a[k] != b[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func newRequestGen(t *testing.T, seed int64) *requestGen {
	t.Helper()
	h := newHarnessOf(t, stored)
	f := &requestGen{t: t, h: h, r: rand.New(rand.NewSource(seed)), pool: map[string][]string{}, etags: map[string]string{}, gave: map[string]string{}, bodies: map[string][]string{}, seenBad: map[string]int{},
		status: map[string]map[int]int{}, warn: map[string][]any{}, mood: map[string]string{}, why: map[string]map[string]int{}, epoch: map[string]int64{}, hidden: map[string][]string{}}
	var err error
	if f.db, err = sql.Open("sqlite", "file:"+h.hub.path+"?mode=ro&_pragma=busy_timeout(5000)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.db.Close() })
	ctx := context.Background()
	var clusters []string
	for i, name := range []string{"alpha-shown", "beta-shown", "gamma-secretname", "delta-secretname"} {
		cl := attach(t, h, name)
		o := observation(cl.Id, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
		for j := range o.Machines {
			o.Machines[j].UID, o.Machines[j].Machine.Addresses = importAddresses[j], []string{importAddresses[j]}
			if i >= 2 {
				o.Machines[j].Machine.Hostname += "-" + name
			}
			id := memory.MachineID(cl.Id, importAddresses[j])
			f.pool["machineId"] = append(f.pool["machineId"], id)
			f.pool["machineId@"+cl.Id] = append(f.pool["machineId@"+cl.Id], id)
			f.hidden[cl.Id] = append(f.hidden[cl.Id], id)
		}
		if err := h.srv.Observe(cl.Id, o); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.SetAgentMode(cl.Id, true, true); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.SetAgentUpgradesChecks(cl.Id); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.SayConfigImport(cl.Id, "allowed"); err != nil {
			t.Fatal(err)
		}
		allowApply(t, h, cl)
		if err := h.srv.SetAgentUpgradesChecks(cl.Id); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.SayConfigImport(cl.Id, "allowed"); err != nil {
			t.Fatal(err)
		}
		in, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)})
		if err != nil || in.JSON201 == nil {
			t.Fatalf("intent %v %s", err, in.Body)
		}
		l := newLayer(t, h, cl.Id, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: intentV2})
		f.pool["layerId"] = append(f.pool["layerId"], l.Id)
		ci, err := h.c.CreateConfigImportWithResponse(ctx, cl.Id, nil, client.ConfigImportCreate{})
		if err != nil || ci.JSON201 == nil {
			t.Fatalf("import %v %s", err, ci.Body)
		}
		m := f.pool["machineId"][len(f.pool["machineId"])-3:]
		if err := h.srv.ReadConfigImport(ci.JSON201.Id, []intent.ImportMachine{importedMachine(m[0], "controlplane", "cp-1", "a"), importedMachine(m[1], "controlplane", "cp-2", "a"),
			importedMachine(m[2], "worker", "w-1", "b")}, map[string]server.ConfigImportMachineReason{}); err != nil {
			t.Fatal(err)
		}
		f.pool["configImportId"] = append(f.pool["configImportId"], ci.JSON201.Id)
		f.pool["configImportId@"+cl.Id], f.pool["layerId@"+cl.Id] = []string{ci.JSON201.Id}, []string{l.Id}
		f.hidden[cl.Id] = append(f.hidden[cl.Id], cl.Id, name, ci.JSON201.Id, l.Id)
		clusters = append(clusters, cl.Id)
	}
	f.pool["clusterId"] = slices.Clone(clusters)
	for _, cl := range clusters {
		f.session(cl)
	}
	for i := range 3 {
		f.pool["clusterId"] = append(f.pool["clusterId"], createCluster(t, h, fmt.Sprintf("pending-%d", i)).Id)
	}

	// Callers.
	admin := h.userID
	fleet := func(string) bool { return true }
	two := func(id string) bool { return id != clusters[2] && id != clusters[3] }
	person := func(name string, role client.Role, sees func(string) bool, ids ...string) *credential {
		u := h.hub.user(t, name)
		if role != "" {
			b := bind(t, h, client.SubjectKindUser, u, role, ids...)
			f.pool["roleBindingId"] = append(f.pool["roleBindingId"], b.Id)
		}
		cr := h.hub.session(t, u)
		f.callers = append(f.callers, genCaller{name: name, cred: cr, sees: sees})
		return cr
	}
	adminCred := h.hub.session(t, admin)
	f.callers = append(f.callers, genCaller{name: "admin", cred: adminCred, sees: fleet}, genCaller{name: "admin", cred: adminCred, sees: fleet}, genCaller{name: "admin", cred: adminCred, sees: fleet})
	person("fleet-operator", client.Operator, fleet)
	person("fleet-viewer", client.Viewer, fleet)
	op := person("two-operator", client.Operator, two, clusters[0], clusters[1])
	person("two-viewer", client.Viewer, two, clusters[0], clusters[1])
	person("nobody", "", func(string) bool { return false })
	tk := issue(t, h, op, client.Operator, clusters[0])
	one := func(id string) bool { return id == clusters[0] }
	lt := limitedToken(t, as(t, h, op), clusters[0])
	f.callers = append(f.callers, genCaller{name: "token-one-operator", cred: &credential{bearer: tk.Secret}, sees: one}, genCaller{name: "token-limited", cred: &credential{bearer: lt.Secret}, sees: one},
		genCaller{name: "anonymous", sees: func(string) bool { return false }})
	f.pool["tokenId"] = []string{tk.Id, lt.Id}
	for i := range 6 {
		u := createUser(t, h, fmt.Sprintf("extra-%d", i))
		f.pool["userId"] = append(f.pool["userId"], u.Id)
	}
	for _, p := range sortedKeys(h.doc.Paths.Map()) {
		item := h.doc.Paths.Find(p)
		for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
			if o := item.GetOperation(m); o != nil && o.OperationID != "streamEvents" && strings.Contains(o.OperationID, os.Getenv("MINOSD_REQUESTS_OPERATION")) {
				f.ops = append(f.ops, genOp{o.OperationID, m, p, o, item})
			}
		}
	}
	f.harvest(adminCred)
	return f
}

// harvest reads the ids of the fleet-wide lists into the pools.
func (f *requestGen) harvest(cred *credential) {
	for path, kind := range map[string]string{"/api/v1alpha1/changes": "changeId", "/api/v1alpha1/operations": "operationId", "/api/v1alpha1/audit-events": "auditId"} {
		a := f.send(genCaller{cred: cred}, genRequest{op: genOp{method: "GET"}, path: path})
		var v struct{ Items []struct{ Id string } }
		if a.status != 200 || json.Unmarshal(a.body, &v) != nil {
			f.t.Fatalf("harvest %s: %d %s", path, a.status, a.body)
		}
		for _, i := range v.Items[:min(len(v.Items), 12)] {
			f.pool[kind] = append(f.pool[kind], i.Id)
		}
	}
}

// The run of every day: a fixed seed, so that it is the same requests each
// time (ids and times are the hub's), in a few seconds. A long run takes
// other seeds:
//
//	MINOSD_REQUESTS_SEED=7 MINOSD_REQUESTS=9000 go test ./internal/api/conformance \
//	  -run '^TestGeneratedRequestsKeepThePromises$' -count=1 -v -timeout 15m
//
// MINOSD_REQUESTS_OPERATION keeps to the operations whose id contains it. A
// failure names the request; the seed and the number of requests bring it
// back.
const (
	requestsSeed = 5
	requestsSent = 300
)

func requestsWanted(t *testing.T) (seed int64, n int, long bool) {
	t.Helper()
	seed, n = requestsSeed, requestsSent
	if raceBuild {
		n /= 2
	}
	for name, set := range map[string]func(int64){"MINOSD_REQUESTS_SEED": func(v int64) { seed = v }, "MINOSD_REQUESTS": func(v int64) { n = int(v) }} {
		if s := os.Getenv(name); s != "" {
			v, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				t.Fatalf("%s=%q is no number", name, s)
			}
			set(v)
			long = true
		}
	}
	t.Logf("MINOSD_REQUESTS_SEED=%d MINOSD_REQUESTS=%d", seed, n)
	return seed, n, long
}

// TestGeneratedRequestsKeepThePromises sends each operation but the event
// stream at least one generated request, and draws the rest. What is sent is
// held to what the contract promises of every operation: no 5xx and no panic;
// the answer is the one the contract declares, its headers too; a refused
// request changes nothing in the store; an accepted change sent again changes
// nothing and is answered the same; what was written is read back; a body the
// hub would change or read in part, and a cursor of another list, are not
// taken; and a caller is not shown what it may not see, a refusal being the
// same for a hidden object as for one that is not there.
//
// The run of every day is no proof for every operation: nearly half of them
// only refuse the few requests they get, so what is said of an accepted
// change, or of a list, is held there for the others. A long run reaches
// more, and names the ones that it did not.
func TestGeneratedRequestsKeepThePromises(t *testing.T) {
	seed, n, long := requestsWanted(t)
	f := newRequestGen(t, seed)
	keep := map[string]bool{}
	all := f.pool["clusterId"]
	for _, id := range append(slices.Clone(all[:len(all)-1]), f.pool["tokenId"]...) { // the last one may be deleted
		keep[id] = true
	}
	for _, id := range f.pool["roleBindingId"] {
		keep[id] = true
	}
	// Each operation has its turn first, in an order of the seed, until one
	// request of it is sent; the rest is drawn.
	due := slices.Clone(f.ops)
	f.r.Shuffle(len(due), func(i, j int) { due[i], due[j] = due[j], due[i] })
	for f.n = 0; f.n < n; f.n++ {
		if f.p(.05) {
			f.agent()
		}
		if f.p(.06) {
			f.keep()
		}
		if f.n%400 == 399 {
			f.harvest(f.callers[0].cred)
		}
		o := f.ops[f.r.Intn(len(f.ops))]
		first := len(due) > 0
		if first {
			o = due[0]
		}
		q := f.request(o)
		if !first && (o.id == "deleteClusterIntent" || o.id == "deleteIntentLayer" || o.id == "deleteConfigImport") && f.p(.7) {
			continue
		}
		// The fleet the callers stand on stays.
		stands := func() bool {
			return (o.id == "deleteCluster" || o.id == "deleteRoleBinding" || o.id == "deleteToken" || o.id == "replaceRoleBinding") && keep[q.params["id"]]
		}
		for range 50 {
			if !first || !stands() {
				break
			}
			q = f.request(o)
		}
		if stands() {
			if first { // its turn comes again
				due = append(due[1:], o)
			}
			continue
		}
		if first {
			due = due[1:]
		}
		c := f.callers[f.r.Intn(len(f.callers))]
		if f.p(.5) {
			c = f.callers[0]
		}
		var before map[string]string
		write := o.method != "GET"
		if write {
			before = f.print()
		}
		// A fresh etag now and then, or no write after the first succeeds.
		if write && f.p(.7) {
			for i := range q.header {
				if q.header[i][0] == "If-Match" {
					base := strings.TrimSuffix(strings.TrimSuffix(q.path, "/edits"), "/reverts")
					if g := f.send(f.callers[0], genRequest{op: genOp{method: "GET"}, path: base}); g.header.Get("ETag") != "" {
						q.header[i][1] = g.header.Get("ETag")
					}
				}
			}
		}
		a := f.send(c, q)
		f.check(c, q, a)
		if write && a.status >= 400 {
			if d := changedTables(before, f.print()); len(d) > 0 {
				f.bad("4xx changed the store "+o.id, "%v: %s as %s -> %d %s\n%s", d, o.id, c.name, a.status, a.body, q)
			}
		}
		f.absent(c, q, a)
		// The same again.
		if write && a.status < 300 && f.p(.6) {
			f.again(c, q, a)
		}
	}
	if len(due) > 0 {
		t.Errorf("%d operations had no request in %d: the first is %s", len(due), n, due[0].id)
	}
	if long {
		for _, k := range sortedKeys(f.status) {
			t.Logf("%-34s %v", k, f.status[k])
		}
		for _, o := range f.ops {
			if !slices.ContainsFunc(slices.Collect(maps.Keys(f.status[o.id])), func(s int) bool { return s < 300 }) {
				t.Logf("never answered 2xx: %s: %v", o.id, f.why[o.id])
			}
		}
		for _, k := range sortedKeys(f.why) {
			if strings.HasPrefix(k, "keep: ") || strings.HasPrefix(k, "agent: ") {
				t.Logf("%s: %v", k, f.why[k])
			}
		}
		t.Logf("hidden against absent asked %d times", f.asked)
	}
	if strings.Contains(f.h.hub.logs.String(), "handler panicked") {
		t.Errorf("a handler panicked")
	}
}

var idPattern = regexp.MustCompile(`\b([a-z]{2,3}-)([0-9a-f]{20,40})\b`)

// absent asks a refused request again with every id the caller may not know
// of (all of them, for one who sees no fleet) turned into an id nobody has,
// and holds the two answers to be one.
func (f *requestGen) absent(c genCaller, q genRequest, a genResponse) {
	if c.cred == nil || c.sees("cl-none") || (q.op.method != "GET" && a.status < 400) || f.p(.3) {
		return
	}
	n := 0
	turn := func(s string) string {
		return idPattern.ReplaceAllStringFunc(s, func(id string) string {
			if strings.HasPrefix(id, "cl-") && c.sees(id) && slices.Contains(f.pool["clusterId"], id) {
				return id
			}
			for cl, names := range f.hidden {
				if c.sees(cl) && slices.Contains(names, id) {
					return id
				}
			}
			for k, ids := range f.pool {
				if _, cl, ok := strings.Cut(k, "@"); ok && c.sees(cl) && slices.Contains(ids, id) {
					return id
				}
			}
			if a.status < 400 { // shown to this caller: no question
				return id
			}
			n++
			i := strings.IndexByte(id, '-') + 1
			return id[:i] + strings.Repeat("0", len(id)-i)
		})
	}
	q2 := q
	q2.path, q2.query, q2.body = turn(q.path), turn(q.query), turn(q.body)
	if n == 0 {
		return
	}
	b := f.send(c, q2)
	f.asked++
	if b.status != a.status || turn(string(b.body)) != turn(string(a.body)) {
		f.bad("hidden differs from absent "+q.op.id, "as %s: %d %s against %d %s\n%s\nabsent %s", c.name, a.status, a.body, b.status, b.body, q, q2)
	}
}

// again sends an accepted write a second time and reads the object back.
func (f *requestGen) again(c genCaller, q genRequest, a genResponse) {
	key := ""
	for _, h := range q.header {
		if h[0] == "Idempotency-Key" {
			key = h[1]
		}
	}
	before := f.print()
	b := f.send(c, q)
	switch {
	case q.op.method == "PUT":
		if b.status != 200 {
			f.bad("PUT twice "+q.op.id, "the second -> %d %s; the first %s\n%s", b.status, b.body, cutText(string(a.body), 500), q)
		} else if a.header.Get("ETag") != b.header.Get("ETag") {
			f.bad("PUT twice etag "+q.op.id, "%s then %s\n%s", a.header.Get("ETag"), b.header.Get("ETag"), q)
		} else if d := changedTables(before, f.print()); len(d) > 0 {
			f.bad("PUT twice wrote "+q.op.id, "%v\n%s", d, q)
		}
	case key != "" && a.status == 201:
		if b.status != 201 && b.status != 409 {
			f.bad("replay "+q.op.id, "%d %s\n%s", b.status, b.body, q)
		} else if b.status == 201 && !bytes.Equal(a.body, b.body) {
			f.bad("replay differs "+q.op.id, "%s\nthen %s\n%s", a.body, b.body, q)
		} else if d := changedTables(before, f.print()); len(d) > 0 {
			f.bad("replay wrote "+q.op.id, "%v\n%s", d, q)
		}
	case q.op.method == "DELETE":
		if b.status != 404 {
			f.bad("DELETE twice "+q.op.id, "%d %s\n%s", b.status, b.body, q)
		}
	}
	f.check(c, q, b)
	// Read after write.
	at := a.header.Get("Location")
	if q.op.method == "PUT" {
		at = q.path
	}
	if at == "" || a.header.Get("ETag") == "" || q.op.method == "DELETE" {
		return
	}
	g := f.send(c, genRequest{op: genOp{method: "GET"}, path: at})
	if g.status == 404 && key != "" {
		return // a replay of a create whose object was deleted since
	}
	if g.status != 200 {
		f.bad("read after write "+q.op.id, "GET %s -> %d %s\n%s", at, g.status, g.body, q)
		return
	}
	if e := g.header.Get("ETag"); q.op.method == "PUT" && e != b.header.Get("ETag") && b.header.Get("ETag") != "" {
		f.bad("read after write etag "+q.op.id, "GET %s: %s, the write said %s\n%s", at, e, b.header.Get("ETag"), q)
	}
	if q.op.method == "POST" && g.header.Get("ETag") != a.header.Get("ETag") {
		return // a replay of a create whose object was changed since
	}
	var sent, got map[string]any
	if json.Unmarshal([]byte(q.body), &sent) != nil || json.Unmarshal(g.body, &got) != nil {
		return
	}
	for k, v := range sent {
		x, _ := json.Marshal(v)
		y, _ := json.Marshal(got[k])
		if q.op.id == "replaceNotificationReadMark" || k == "takeOffer" || k == "target" && bytes.Contains(x, []byte("mac")) {
			continue
		}
		if !bytes.Equal(x, y) && got[k] != nil {
			f.bad("read after write differs "+q.op.id+" "+k, "sent %s, read %s\n%s", cutText(string(x), 600), cutText(string(y), 600), q)
		} else if got[k] == nil && v != nil {
			f.bad("read after write lacks "+q.op.id+" "+k, "sent %s\n%s", cutText(string(x), 600), q)
		}
	}
}
