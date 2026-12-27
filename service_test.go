package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/thingspanel/device-connector-sdk-go"
)

type fixture struct {
	Count   atomic.Int64
	Failure atomic.Int64
}

var values = map[string]float64{"GridActivePower": -320, "GridBuyActiveEnergy": 123456, "ProductionActivePower": 0, "ProductionActiveEnergy": 456789, "EssDischargePower": 275, "EssSoc": 77}

func (f *fixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Count.Add(1)
	if r.Method != http.MethodGet {
		w.WriteHeader(405)
		return
	}
	u, p, ok := r.BasicAuth()
	if !ok || u != "x" || p != "lab-read-password" {
		w.WriteHeader(401)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/rest/channel/_sum/")
	value, ok := values[name]
	if !ok {
		w.WriteHeader(404)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	units := map[string]string{"GridActivePower": "W", "GridBuyActiveEnergy": "Wh", "ProductionActivePower": "W", "ProductionActiveEnergy": "Wh", "EssDischargePower": "W", "EssSoc": "%"}
	if name == "EssSoc" {
		switch f.Failure.Load() {
		case 1:
			w.WriteHeader(503)
			return
		case 2:
			fmt.Fprint(w, `{"address":"_sum/EssSoc","type":"INTEGER","unit":"%","value":null}`)
			return
		case 3:
			value = 101
		case 4:
			units[name] = "W"
		case 5:
			fmt.Fprint(w, `{"address":"_sum/other","type":"INTEGER","unit":"%","value":5}`)
			return
		case 6:
			w.Header().Set("Retry-After", "20")
			w.WriteHeader(429)
			return
		}
	}
	// OpenEMS can omit address, FENECON includes it.
	doc := map[string]any{"type": "INTEGER", "unit": units[name], "value": value, "accessMode": "RO"}
	if name != "ProductionActivePower" {
		doc["address"] = "_sum/" + name
	}
	_ = json.NewEncoder(w).Encode(doc)
}
func voucherFor(u, profile string) map[string]any {
	return map[string]any{"base_url": u, "site_id": "site-one", "profile": profile, "username": "x", "password": "lab-read-password", "interval_seconds": 10, "timeout_seconds": 3}
}
func configFor(t *testing.T, u, p string) pollConfig {
	t.Helper()
	c, e := parseConfig(voucherFor(u, p))
	if e != nil {
		t.Fatal(e)
	}
	return c
}
func discover(t *testing.T, h *handler, v map[string]any) sdk.DiscoveredDevice {
	t.Helper()
	d, e := h.ListDevices(context.Background(), sdk.DeviceListRequest{Voucher: marshal(v), Page: 1, PageSize: 10})
	if e != nil || d.Total != 1 || len(d.List) != 1 {
		t.Fatalf("discovery failed: %#v %v", d, e)
	}
	return d.List[0]
}
func bindConfig(t *testing.T, v map[string]any, d sdk.DiscoveredDevice) map[string]any {
	t.Helper()
	cfg := clone(v)
	var m map[string]any
	if e := json.Unmarshal([]byte(d.ProtocolConfig), &m); e != nil {
		t.Fatal(e)
	}
	if m["device_number"] != d.DeviceNumber || m["remote_id"] == "" || len(m) != 2 || strings.Contains(d.ProtocolConfig, "password") {
		t.Fatal("bad identity or leaked credential", m)
	}
	for k, x := range m {
		cfg[k] = x
	}
	return cfg
}
func TestAllProfilesAndRequiredChannels(t *testing.T) {
	f := &fixture{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	expected := map[string]map[string]any{"grid": {"grid_power": float64(-320), "grid_import_energy": 123.456}, "pv": {"pv_power": float64(0), "pv_energy": 456.789}, "battery": {"battery_power": float64(275), "battery_soc": float64(77)}}
	cidrs, _ := parseAllowCIDRs("127.0.0.1/32")
	for p, fields := range expected {
		c := configFor(t, srv.URL, p)
		s, e := poll(context.Background(), c, makeHTTPClient(c, cidrs...), time.Now())
		if e != nil || len(s) != 1 || len(s[0].Values) != 2 {
			t.Fatalf("%s: %#v %v", p, s, e)
		}
		for k, v := range fields {
			if s[0].Values[k] != v {
				t.Errorf("%s %s got %v expected %v", p, k, s[0].Values[k], v)
			}
		}
	}
	c := configFor(t, srv.URL, "all")
	client := makeHTTPClient(c, cidrs...)
	s, e := poll(context.Background(), c, client, time.Now())
	if e != nil || len(s) != 1 || len(s[0].Values) != 6 {
		t.Fatalf("%#v %v", s, e)
	}
	for n := int64(1); n <= 6; n++ {
		f.Failure.Store(n)
		s, e := poll(context.Background(), c, client, time.Now())
		if e == nil || len(s) > 0 {
			t.Fatalf("failure %d accepted", n)
		}
	}
	f.Failure.Store(0)
	if _, e := poll(context.Background(), c, client, time.Now()); e != nil {
		t.Fatal(e)
	}
}
func TestReadOnlyIdentityAndCredentialLifecycle(t *testing.T) {
	f := &fixture{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	h := newHandler(sdk.ConnectorInfo{})
	defer h.clearBindings()
	v := voucherFor(srv.URL, "all")
	d := discover(t, h, v)
	if d2 := discover(t, h, v); d2.DeviceNumber != d.DeviceNumber || f.Count.Load() != 6 {
		t.Fatal("identity or cache changed")
	}
	cfg := bindConfig(t, v, d)
	ctx := context.Background()
	if e := h.OnDeviceAdd(ctx, sdk.DeviceAddRequest{DeviceID: "platform-uuid", DeviceConfig: cfg, AccessToken: "first-device-token"}); e != nil {
		t.Fatal(e)
	}
	var published []string
	h.publishOverride = func(id, tok string, m map[string]any, online bool) error {
		if id != "platform-uuid" {
			t.Fatal("wrong backend ID")
		}
		if online && m["pv_power"] != float64(0) {
			t.Fatal("zero lost")
		}
		published = append(published, fmt.Sprintf("%s %t", tok, online))
		return nil
	}
	h.runJob(ctx, h.jobs()[0])
	if len(published) != 1 || published[0] != "first-device-token true" {
		t.Fatal(published)
	}
	h.runJob(ctx, h.jobs()[0])
	if len(published) != 1 {
		t.Fatal("duplicate emission")
	}
	stale := h.jobs()[0]
	if e := h.OnDeviceAdd(ctx, sdk.DeviceAddRequest{DeviceID: "platform-uuid", DeviceConfig: cfg, AccessToken: "rotated-device-token"}); e != nil {
		t.Fatal(e)
	}
	h.runJob(ctx, stale)
	if len(published) != 1 {
		t.Fatal("stale generation emitted")
	}
	h.runJob(ctx, h.jobs()[0])
	if published[1] != "rotated-device-token true" {
		t.Fatal(published)
	}
	state, e := h.stateFor(configFor(t, srv.URL, "all"))
	if e != nil {
		t.Fatal(e)
	}
	state.mu.Lock()
	state.next = time.Time{}
	state.mu.Unlock()
	f.Failure.Store(2)
	h.runJob(ctx, h.jobs()[0])
	if published[2] != "rotated-device-token false" {
		t.Fatal(published)
	}
	f.Failure.Store(0)
	state.mu.Lock()
	state.next = time.Time{}
	state.mu.Unlock()
	h.runJob(ctx, h.jobs()[0])
	if published[3] != "rotated-device-token true" {
		t.Fatal(published)
	}
	if e := h.OnDeviceDelete(ctx, sdk.DeviceDeleteRequest{DeviceID: "platform-uuid"}); e != nil {
		t.Fatal(e)
	}
	if len(h.jobs()) != 0 {
		t.Fatal("unbind did not stop jobs")
	}
	invalid := clone(cfg)
	invalid["device_number"] = "svc-platform-assigned"
	if h.OnDeviceAdd(ctx, sdk.DeviceAddRequest{DeviceID: "wrong", DeviceConfig: invalid, AccessToken: "token"}) == nil {
		t.Fatal("accepted platform assigned number")
	}
	wrong := voucherFor(srv.URL, "all")
	wrong["password"] = "bad"
	if c, e := h.ListDevices(ctx, sdk.DeviceListRequest{Voucher: marshal(wrong)}); e == nil || c.Total > 0 {
		t.Fatal("wrong auth leaked cached data")
	}
}
func TestSDKDiscoveryAndMockReconcile(t *testing.T) {
	f := &fixture{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	var binding map[string]any
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/plugin/service/access/list" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer runtime-only" {
			t.Errorf("wrong route %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		if binding == nil {
			fmt.Fprint(w, `{"code":0,"data":[]}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{binding}})
	}))
	defer backend.Close()
	h := newHandler(sdk.ConnectorInfo{ServiceIdentifier: "openems-local", InstanceID: "mock", BackendURL: backend.URL, RuntimeToken: "runtime-only"})
	defer h.clearBindings()
	server := sdk.NewServer(h.info, h)
	// SDK HTTP API uses real router; served via Handler()
	sdkHTTP := httptest.NewServer(server)
	defer sdkHTTP.Close()
	v := voucherFor(srv.URL, "battery")
	urlx := sdkHTTP.URL + "/api/v1/plugin/device/list?voucher=" + url.QueryEscape(marshal(v)) + "&page=1&page_size=10"
	r, e := http.Get(urlx)
	if e != nil {
		t.Fatal(e)
	}
	var docs map[string]any
	_ = json.NewDecoder(r.Body).Decode(&docs)
	r.Body.Close()
	if r.StatusCode != 200 || !strings.Contains(marshal(docs), "device_number") || strings.Contains(marshal(docs), "lab-read-password") {
		t.Fatalf("bad sdk discovery %v %v", r.StatusCode, docs)
	}
	d := discover(t, h, v)
	binding = map[string]any{"voucher": marshal(v), "devices": []any{map[string]any{"id": "real-platform-id", "device_number": "svc-platform-number", "protocol_config": d.ProtocolConfig, "voucher": marshal(map[string]any{"username": "device-token"})}}}
	if e := reconcileOnce(context.Background(), server.Platform(), h); e != nil {
		t.Fatal(e)
	}
	cfg, tok := h.snapshot()
	if tok["real-platform-id"] != "device-token" || cfg["real-platform-id"]["device_number"] != d.DeviceNumber {
		t.Fatal("runtime identity mismatch")
	}
	binding = nil
	if e := reconcileOnce(context.Background(), server.Platform(), h); e != nil || len(h.jobs()) != 0 {
		t.Fatal("reconcile unbind", e)
	}
}
func TestURLAndEgressSecurity(t *testing.T) {
	for _, u := range []string{"http://x:bad@localhost", "http://localhost/rest", "http://localhost?password=secret", "http://localhost/#foo", "file:///tmp/a", "http://169.254.169.254", "http://localhost:0"} {
		if _, e := parseConfig(voucherFor(u, "grid")); e == nil {
			t.Errorf("unsafe URL accepted: %s", u)
		}
	}
	if _, e := parseAllowCIDRs("0.0.0.0/0"); e == nil {
		t.Fatal("allow-all accepted")
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "http://127.0.0.1:1234/", 302) }))
	defer bad.Close()
	c := configFor(t, bad.URL, "grid")
	allow, _ := parseAllowCIDRs("127.0.0.1/32")
	if _, e := poll(context.Background(), c, makeHTTPClient(c, allow...), time.Now()); e == nil {
		t.Fatal("redirect allowed")
	}
	allow, _ = parseAllowCIDRs("192.0.2.10/32")
	if _, e := poll(context.Background(), c, makeHTTPClient(c, allow...), time.Now()); e == nil {
		t.Fatal("outside allowlist accepted")
	}
}

func TestReadOnlyCommandAndSchema(t *testing.T) {
	h := newHandler(sdk.ConnectorInfo{})
	srv := httptest.NewServer(sdk.NewServer(sdk.ConnectorInfo{ServiceIdentifier: "openems-local", InstanceID: "test"}, h))
	defer srv.Close()
	for endpoint, required := range map[string]string{"/health": "ok", "/api/v1/form/config": "profile", "/api/v1/form/config?form_type=CFG": "device_number"} {
		r, e := http.Get(srv.URL + endpoint)
		if e != nil {
			t.Fatal(e)
		}
		var v any
		_ = json.NewDecoder(r.Body).Decode(&v)
		r.Body.Close()
		if r.StatusCode != 200 || !strings.Contains(marshal(v), required) {
			t.Fatal(endpoint, r.StatusCode, v)
		}
	}
	r, e := http.Post(srv.URL+"/api/v1/device/command", "application/json", strings.NewReader(`{"device_id":"id","command":{"set":1}}`))
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	if r.StatusCode >= 200 && r.StatusCode < 300 {
		t.Fatal("read-only command accepted")
	}
}
func TestRateBackoffAndCredentialIsolation(t *testing.T) {
	f := &fixture{}
	up := httptest.NewServer(f)
	defer up.Close()
	h := newHandler(sdk.ConnectorInfo{})
	c := configFor(t, up.URL, "battery")
	f.Failure.Store(6)
	state, e := h.stateFor(c)
	if e != nil {
		t.Fatal(e)
	}
	_, _, e = state.samplesDue(context.Background(), c)
	if e == nil || time.Until(state.next) < 19*time.Second {
		t.Fatal("retry-after ignored")
	}
	_, _, _ = state.samplesDue(context.Background(), c)
	if f.Count.Load() != 2 {
		t.Fatal("backoff not applied")
	}
	other := c
	other.Password = "different"
	otherState, e := h.stateFor(other)
	if e != nil || state == otherState {
		t.Fatal("identity credential isolation")
	}
	if deviceNumber(other, c.SiteID+"-"+c.Profile) != deviceNumber(c, c.SiteID+"-"+c.Profile) {
		t.Fatal("password rotation broke stable external identity")
	}
}
