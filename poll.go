package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type pollConfig struct {
	Endpoint        string
	SiteID          string
	Profile         string
	Username        string
	Password        string
	IntervalSeconds int
	TimeoutSeconds  int
}

type sample struct {
	ID, Name string
	Values   map[string]any
	Observed time.Time
	Err      error
}
type pollError struct {
	reason     string
	retryAfter time.Duration
}

func (e *pollError) Error() string { return e.reason }

var sitePattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$")
var profiles = map[string][]channel{
	"grid":    {{"GridActivePower", "grid_power", "W", 1}, {"GridBuyActiveEnergy", "grid_import_energy", "Wh", .001}},
	"pv":      {{"ProductionActivePower", "pv_power", "W", 1}, {"ProductionActiveEnergy", "pv_energy", "Wh", .001}},
	"battery": {{"EssDischargePower", "battery_power", "W", 1}, {"EssSoc", "battery_soc", "%", 1}},
}

type channel struct {
	name, key, unit string
	scale           float64
}

func seconds(v map[string]any, k string, defaultValue, min, max int) (int, error) {
	raw, ok := v[k]
	if !ok || raw == nil {
		return defaultValue, nil
	}
	var i int
	switch n := raw.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || n < float64(min) || n > float64(max) {
			return 0, fmt.Errorf("invalid %s", k)
		}
		i = int(n)
	case int:
		i = n
	case string:
		var e error
		i, e = strconv.Atoi(n)
		if e != nil {
			return 0, fmt.Errorf("invalid %s", k)
		}
	case json.Number:
		n64, e := n.Int64()
		if e != nil || n64 < int64(min) || n64 > int64(max) {
			return 0, fmt.Errorf("invalid %s", k)
		}
		i = int(n64)
	default:
		return 0, fmt.Errorf("invalid %s", k)
	}
	if i < min || i > max {
		return 0, fmt.Errorf("invalid %s", k)
	}
	return i, nil
}
func parseConfig(v map[string]any) (pollConfig, error) {
	c := pollConfig{SiteID: value(v, "site_id"), Profile: value(v, "profile"), Username: value(v, "username")}
	if c.Username == "" {
		c.Username = "x"
	}
	c.Password, _ = v["password"].(string)
	endpoint := value(v, "base_url")
	u, e := url.Parse(endpoint)
	if e != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || (u.Path != "" && u.Path != "/") || u.RawPath != "" || u.Opaque != "" {
		return c, errors.New("base_url must be an absolute HTTP(S) origin only; no path, query, credentials, fragment")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && blockedAddress(ip) {
		return c, errors.New("forbidden address")
	}
	if len(endpoint) > 512 || strings.ContainsAny(endpoint, "\r\n\t ") {
		return c, errors.New("invalid base_url")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return c, errors.New("invalid port")
		}
	}
	c.Endpoint = u.Scheme + "://" + strings.ToLower(u.Host)
	if !sitePattern.MatchString(c.SiteID) {
		return c, errors.New("site_id must be 1..64 safe characters")
	}
	if _, ok := profiles[c.Profile]; !ok && c.Profile != "all" {
		return c, errors.New("profile must be grid, pv, battery or all")
	}
	if c.Password == "" || len(c.Password) > 1024 || len(c.Username) > 256 || strings.ContainsAny(c.Username, ":\r\n") || strings.ContainsAny(c.Password, "\r\n") {
		return c, errors.New("invalid Basic authentication credentials")
	}
	if c.IntervalSeconds, e = seconds(v, "interval_seconds", 30, 10, 86400); e != nil {
		return c, e
	}
	if c.TimeoutSeconds, e = seconds(v, "timeout_seconds", 8, 1, 30); e != nil {
		return c, e
	}
	return c, nil
}
func groupKey(c pollConfig) string {
	b, _ := json.Marshal(c)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func deviceNumber(c pollConfig, id string) string {
	h := sha256.Sum256([]byte(c.Endpoint + "\x00" + c.Username + "\x00" + id))
	return "openems-" + hex.EncodeToString(h[:12])
}

func channelList(p string) []channel {
	if p != "all" {
		return profiles[p]
	}
	var result []channel
	for _, k := range []string{"grid", "pv", "battery"} {
		result = append(result, profiles[k]...)
	}
	return result
}

func readChannel(ctx context.Context, c pollConfig, client *http.Client, ch channel, now time.Time) (float64, error) {
	// Path never comes from tenant-controlled configuration. Read only.
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, c.Endpoint+"/rest/channel/_sum/"+ch.name, nil)
	if e != nil {
		return 0, errors.New("invalid request")
	}
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(c.Username, c.Password)
	resp, e := client.Do(req)
	if e != nil {
		return 0, errors.New("channel request network/timeout/TLS error")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		pe := &pollError{reason: fmt.Sprintf("channel HTTP status %d", resp.StatusCode)}
		if resp.StatusCode == 429 || resp.StatusCode == 503 {
			raw := strings.TrimSpace(resp.Header.Get("Retry-After"))
			if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 86400 {
				pe.retryAfter = time.Duration(n) * time.Second
			} else if t, err := http.ParseTime(raw); err == nil && t.After(now) {
				pe.retryAfter = t.Sub(now)
			}
		}
		return 0, pe
	}
	const limit = 64 << 10
	raw, e := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if e != nil || len(raw) > limit {
		return 0, errors.New("channel response read/size limit")
	}
	var obj map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if e := dec.Decode(&obj); e != nil || obj == nil {
		return 0, errors.New("invalid channel object")
	}
	if dec.Decode(new(any)) != io.EOF {
		return 0, errors.New("trailing channel JSON")
	}
	if address, exists := obj["address"]; exists && address != "_sum/"+ch.name {
		return 0, errors.New("unexpected channel address")
	}
	if obj["unit"] != ch.unit {
		return 0, errors.New("channel unit mismatch")
	}
	typ, ok := obj["type"].(string)
	if !ok || (typ != "INTEGER" && typ != "LONG" && typ != "FLOAT" && typ != "DOUBLE") {
		return 0, errors.New("unexpected channel type")
	}
	num, ok := obj["value"].(json.Number)
	if !ok {
		return 0, errors.New("missing/non-numeric channel value")
	}
	f, e := num.Float64()
	if e != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, errors.New("invalid channel value")
	}
	if ch.unit == "%" && (f < 0 || f > 100) {
		return 0, errors.New("soc outside 0..100")
	}
	if ch.unit == "Wh" && f < 0 {
		return 0, errors.New("negative cumulative energy")
	}
	return f * ch.scale, nil
}

func poll(ctx context.Context, c pollConfig, client *http.Client, now time.Time) ([]sample, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.TimeoutSeconds)*time.Second)
	defer cancel()
	id := c.SiteID + "-" + c.Profile
	s := sample{ID: id, Name: "OpenEMS/FENECON " + id, Values: map[string]any{}, Observed: now.UTC()}
	// All channels required for the chosen profile; discard partial snapshots.
	for _, ch := range channelList(c.Profile) {
		x, e := readChannel(ctx, c, client, ch, now)
		if e != nil {
			return nil, e
		}
		s.Values[ch.key] = x
	}
	if len(s.Values) == 0 {
		return nil, errors.New("empty profile")
	}
	return []sample{s}, nil
}
