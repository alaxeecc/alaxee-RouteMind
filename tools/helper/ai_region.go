package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ISO 3166-1 snapshot, checked 2026-12-23. Both lists have subnational
// exceptions in UA which country-only evidence cannot resolve. Omit it.
// https://www.anthropic.com/legal/supported-regions
// https://developers.openai.com/api/docs/supported-countries
const sharedRegions = `AD AE AG AL AM AO AR AT AU AZ BA BB BD BE BF BG BH BI BJ BN BO BR BS BT BW BZ
CA CD CF CG CH CI CL CM CO CR CV CY CZ DE DJ DK DM DO DZ EC EE EG ER ES ET FI FJ FM FR
GA GB GD GE GH GM GN GQ GR GT GW GY HN HR HT HU ID IE IL IN IQ IS IT JM JO JP KE KG KH KI KM KN KR KW KZ
LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MG MH MK ML MN MR MT MU MV MW MX MY MZ NA NE NG NI NL NO NP NR NZ
OM PA PE PG PH PK PL PS PT PW PY QA RO RS RW SA SB SC SD SE SG SI SK SL SM SN SO SR SS ST SV SZ TD TG TH TJ TL TM TN TO TR TT TV TW TZ
UG US UY UZ VA VC VN VU WS ZA ZM ZW`
const openAIAdditional = `AF AW AX BL BM FO GF GL GP KY MF MM MQ NC PF PM RE SH SJ TF WF YE YT`

const (
	aiGeoAuto = "-地区优选"
	geoTTL    = 10 * time.Minute
)

var regionPolicy = map[string][]string{
	"RM-Magpie-Claude": strings.Fields(sharedRegions),
	"RM-Magpie-OpenAI": strings.Fields(sharedRegions + " " + openAIAdditional),
}

// The hidden slots are a transport inventory, never an eligibility list. The
// resolved Smart membership is authoritative even for provider-only nodes,
// regexes that JS cannot parse and exclusions that would also match REJECT.
func regionRoute(px map[string]ProxyInfo, service string, cfg aiPoolConfig) (aiPoolRoute, bool) {
	marker, outer := px[service+"-v4"], px[service]
	_, v2 := px[service+"-v2"]
	_, v3 := px[service+"-v3"]
	if v2 || v3 || regionPolicy[service] == nil || marker.Type != "Selector" || !marker.Hidden ||
		len(marker.All) != 2 || marker.All[0] != "REJECT" || marker.All[1] == "" ||
		outer.Type != "Selector" || outer.Hidden || outer.Now != service+aiGeoAuto ||
		!slices.Equal(outer.All, []string{outer.Now, "REJECT"}) {
		return aiPoolRoute{}, false
	}
	auto := px[outer.Now]
	if len(auto.All) == 0 || auto.All[0] != "REJECT" {
		return aiPoolRoute{}, false
	}
	r := aiPoolRoute{current: auto.Now, target: cfg.Target, smart: marker.All[1], lanes: 4}
	if cfg.Pin != nil {
		r.pin = *cfg.Pin
	}
	for _, name := range []string{outer.Now, probeSlot(service, 0), probeSlot(service, 1), probeSlot(service, 2), probeSlot(service, 3)} {
		s := px[name]
		if !s.Hidden || s.Type != "Selector" || !slices.Equal(s.All, auto.All) || !slices.Contains(s.All, s.Now) {
			return aiPoolRoute{}, false
		}
	}
	members := make(map[string]bool)
	if source := px[r.smart]; source.Type == "Smart" && cfg.Target != "" {
		for _, name := range source.All {
			members[name] = true
		}
	}
	for _, name := range auto.All[1:] {
		p := px[name]
		id := aiCandidate{name, p.Provider, p.Type}
		if members[name] && aiLeaf(name, p) && !slices.Contains(cfg.Excluded, id) {
			delete(members, name)
			r.nodes = append(r.nodes, id)
			r.adapterIDs = append(r.adapterIDs, p.ID)
		}
	}
	return r, true
}

// Trace contains an IP and other metadata. Only retain a single valid loc.
func traceRegion(body string) string {
	var code string
	for _, line := range strings.Split(body, "\n") {
		value, found := strings.CutPrefix(strings.TrimSuffix(line, "\r"), "loc=")
		if !found {
			continue
		}
		if code != "" || len(value) != 2 || value[0] < 'A' || value[0] > 'Z' || value[1] < 'A' || value[1] > 'Z' || value == "XX" {
			return ""
		}
		code = value
	}
	return code
}

// Only the isolated integration fixture overrides the HTTPS endpoint and trust roots.
type geoEndpoint struct {
	url string
	tls *tls.Config
}

// Authenticate the actual CONNECT path against the core, not just the local
// port number. Never retry directly, follow redirects, or reuse a tunnel.
func (ep geoEndpoint) lookup(ctx context.Context, ctl *Ctl, service string, lane int, name string) string {
	if regionPolicy[service] == nil || lane < 0 || lane >= 4 {
		return ""
	}
	port := 47900 + lane
	if service == "RM-Magpie-OpenAI" {
		port += 4
	}
	slot := probeSlot(service, lane)
	path := "/proxies/" + url.PathEscape(slot)
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	pinned := func() bool {
		var p ProxyInfo
		return ctl.doContext(ctx, "GET", path, nil, &p) == nil && p.Type == "Selector" && p.Hidden && p.Now == name
	}
	if ctl.doContext(ctx, "PUT", path, map[string]string{"name": name}, nil) != nil || !pinned() {
		return ""
	}
	proxy := &url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(port)}
	tr := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true, DisableCompression: true, TLSClientConfig: ep.tls, MaxResponseHeaderBytes: 32 << 10}
	defer tr.CloseIdleConnections()
	if ep.url == "" {
		ep.url = "https://www.cloudflare.com/cdn-cgi/trace"
	}
	verified := false
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		local, ok := info.Conn.LocalAddr().(*net.TCPAddr)
		if !ok {
			cancel()
			return
		}
		rows, err := ctl.connectionsContext(ctx)
		if err == nil {
			for _, c := range rows {
				m := c.Metadata
				if m.InboundName == "rm-magpie-geo-"+strconv.Itoa(port) && m.SourceIP == "127.0.0.1" &&
					strings.Trim(string(m.SourcePort), `"`) == strconv.Itoa(local.Port) && len(c.Chains) >= 2 && c.Chains[0] == name && hasChain(c, slot) {
					verified = true
					return
				}
			}
		}
		cancel()
	}}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), "GET", ep.url, nil)
	if err != nil || req.URL.Scheme != "https" {
		return ""
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if !verified || resp.StatusCode != http.StatusOK {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(data) > 4096 || !pinned() {
		return ""
	}
	return traceRegion(string(data))
}

type geoSample struct {
	adapter, code string
	at            time.Time
}

type geoVerdict struct {
	Code    string `json:"code"`
	Allowed bool   `json:"allowed"`
}

func geoKey(id aiCandidate) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(id.Name+"\x00"+id.Provider+"\x00"+id.Type)))
}

// Recheck the live exit every round. Cache only backup evidence, scoped to a
// single service/controller and adapter instance. Never persist it as authority.
func (h *aiHealth) screenRegions(ctx context.Context, service string, r aiPoolRoute, now time.Time, lookup func(int, string) string) (aiPoolRoute, map[string]geoVerdict) {
	samples := make([]geoSample, len(r.nodes))
	jobs := make(chan int, len(r.nodes))
	for i, id := range r.nodes {
		old := h.regions[id]
		if id.Name != r.current && old.adapter != "" && old.adapter == r.adapterIDs[i] && old.code != "" && !now.Before(old.at) && now.Sub(old.at) < geoTTL {
			samples[i] = old
		} else {
			jobs <- i
		}
	}
	close(jobs)
	var wg sync.WaitGroup
	for lane := 0; lane < r.lanes; lane++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				samples[i] = geoSample{r.adapterIDs[i], lookup(lane, r.nodes[i].Name), now}
			}
		}()
	}
	wg.Wait()
	h.regions = make(map[aiCandidate]geoSample)
	report := make(map[string]geoVerdict)
	allowed := make([]aiCandidate, 0, len(r.nodes))
	for i, id := range r.nodes {
		s := samples[i]
		h.regions[id] = s
		ok := slices.Contains(regionPolicy[service], s.code)
		report[geoKey(id)] = geoVerdict{s.code, ok}
		if ok && (r.pin == (aiCandidate{}) || r.pin == id) {
			allowed = append(allowed, id)
		}
	}
	r.nodes = allowed
	if !slices.ContainsFunc(allowed, func(id aiCandidate) bool { return id.Name == r.prefer }) {
		r.prefer = ""
	}
	return r, report
}
