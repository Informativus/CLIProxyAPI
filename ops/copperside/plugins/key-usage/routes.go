package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed shell.html
var shell []byte

//go:embed report.html
var reportHTML string
var tmpl = template.Must(template.New("report").Funcs(template.FuncMap{"number": number, "plural": plural, "stamp": stamp, "day": dayLabel}).Parse(reportHTML))

const resource = "/v0/resource/plugins/key-usage/page"
const prefix = "/v0/management/plugins/key-usage"

type obj = map[string]any

func dispatch(method string, raw []byte) (any, error) {
	switch method {
	case "plugin.register", "plugin.reconfigure":
		var req struct {
			Config []byte `json:"config_yaml"`
		}
		if json.Unmarshal(raw, &req) != nil {
			return nil, errors.New("invalid lifecycle request")
		}
		if err := configure(req.Config); err != nil {
			return nil, err
		}
		return obj{"schema_version": 6, "capabilities": obj{"usage_plugin": true, "management_api": true}, "metadata": obj{"Name": "key-usage", "Version": "1.0.0", "Author": "Copperside", "GitHubRepository": "https://github.com/Informativus/CLIProxyAPI", "ConfigFields": []obj{{"Name": "state_file", "Type": "string", "Default": defaultFile, "Description": "JSON state file path"}, {"Name": "timezone", "Type": "string", "Default": "Europe/Moscow", "Description": "IANA time zone for calendar days"}, {"Name": "retention_days", "Type": "integer", "Default": 90, "Description": "Number of calendar days retained"}}}}, nil
	case "management.register":
		return obj{"resources": []obj{{"Path": "/page", "Menu": "Расход по ключам", "Description": "Запросы и токены клиентов"}}, "routes": []obj{{"Method": "GET", "Path": "/plugins/key-usage/report"}, {"Method": "POST", "Path": "/plugins/key-usage/name"}}}, nil
	case "usage.handle":
		var r record
		if json.Unmarshal(raw, &r) != nil {
			return nil, errors.New("invalid usage record")
		}
		current.RLock()
		defer current.RUnlock()
		if current.s != nil {
			current.s.observe(r)
		}
		return obj{}, nil
	case "management.handle":
		var req struct {
			Method, Path string
			Query        url.Values
			Body         []byte
		}
		if json.Unmarshal(raw, &req) != nil {
			return nil, errors.New("invalid management request")
		}
		if req.Method == "GET" && req.Path == resource {
			return response(200, "text/html; charset=utf-8", shell), nil
		}
		current.RLock()
		defer current.RUnlock()
		s := current.s
		if s == nil {
			return response(503, "text/plain", nil), nil
		}
		s.op.Lock()
		defer s.op.Unlock()
		s.drain()
		switch {
		case req.Method == "GET" && req.Path == prefix+"/report":
			p := req.Query.Get("period")
			if p == "" {
				p = "today"
			}
			if p != "today" && p != "7" && p != "30" && p != "all" {
				return response(400, "text/plain", nil), nil
			}
			v := s.report(p, req.Query.Get("key"))
			if req.Query.Get("format") == "json" {
				b, e := json.Marshal(v)
				return response(200, "application/json", b), e
			}
			var b bytes.Buffer
			err := tmpl.Execute(&b, v)
			return response(200, "text/html; charset=utf-8", b.Bytes()), err
		case req.Method == "POST" && req.Path == prefix+"/name":
			var n struct{ ID, Name string }
			if len(req.Body) > 2048 || json.Unmarshal(req.Body, &n) != nil || utf8.RuneCountInString(n.Name) > 80 {
				return response(400, "text/plain", nil), nil
			}
			k := s.data[n.ID]
			if k == nil {
				return response(404, "text/plain", nil), nil
			}
			k.Name = strings.TrimSpace(n.Name)
			s.dirty = true
			return response(204, "text/plain", nil), nil
		}
		return response(404, "text/plain", nil), nil
	}
	return nil, errors.New("unknown method")
}
func response(code int, typ string, body []byte) obj {
	return obj{"StatusCode": code, "Headers": http.Header{"Content-Type": {typ}, "Cache-Control": {"no-store"}, "X-Content-Type-Options": {"nosniff"}, "Referrer-Policy": {"no-referrer"}, "Content-Security-Policy": {"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'"}}, "Body": body}
}

type row struct {
	counts
	ID    string  `json:"id"`
	Mask  string  `json:"mask"`
	Name  string  `json:"name"`
	Last  string  `json:"last_seen"`
	Share float64 `json:"share_percent"`
}
type group struct {
	Label string `json:"label"`
	counts
}
type view struct {
	Period   string  `json:"period"`
	Zone     string  `json:"timezone"`
	Rows     []row   `json:"keys"`
	Selected string  `json:"selected,omitempty"`
	Models   []group `json:"models,omitempty"`
	Days     []group `json:"days,omitempty"`
	Total    counts  `json:"total"`
}

func (s *store) report(p, id string) view {
	v := view{Period: p, Zone: s.Zone, Rows: []row{}}
	cut := ""
	if p != "all" {
		offset := map[string]int{"today": 0, "7": -6, "30": -29}[p]
		cut = time.Now().In(s.loc).AddDate(0, 0, offset).Format(time.DateOnly)
	}
	today := time.Now().In(s.loc).Format(time.DateOnly)
	for k, e := range s.data {
		r := row{ID: k, Name: e.Name, Mask: e.Mask, Last: e.Last.In(s.loc).Format(time.RFC3339)}
		models := map[string]counts{}
		for day, mm := range e.Days {
			if day < cut || day > today {
				continue
			}
			var daily counts
			for model, c := range mm {
				daily.add(c)
				if k == id {
					x := models[model]
					x.add(c)
					models[model] = x
				}
			}
			r.counts.add(daily)
			if k == id {
				v.Days = append(v.Days, group{day, daily})
			}
		}
		if r.Requests == 0 {
			continue
		}
		if k == id {
			v.Selected = e.Name
			if v.Selected == "" {
				v.Selected = e.Mask
			}
			for m, c := range models {
				v.Models = append(v.Models, group{m, c})
			}
		}
		v.Rows = append(v.Rows, r)
		v.Total.add(r.counts)
	}
	for i := range v.Rows {
		if v.Total.Total > 0 {
			v.Rows[i].Share = 100 * float64(v.Rows[i].Total) / float64(v.Total.Total)
		}
	}
	sort.Slice(v.Rows, func(i, j int) bool {
		a, b := v.Rows[i], v.Rows[j]
		if a.Total == b.Total {
			return a.ID < b.ID
		}
		return a.Total > b.Total
	})
	sort.Slice(v.Models, func(i, j int) bool {
		a, b := v.Models[i], v.Models[j]
		if a.Total == b.Total {
			return a.Label < b.Label
		}
		return a.Total > b.Total
	})
	sort.Slice(v.Days, func(i, j int) bool { return v.Days[i].Label > v.Days[j].Label })
	return v
}

func number(n int64) string {
	s := strconv.FormatInt(n, 10)
	start := 0
	if n < 0 {
		start = 1
	}
	for i := len(s) - 3; i > start; i -= 3 {
		s = s[:i] + " " + s[i:]
	}
	return s
}
func plural(n int64, one, few, many string) string {
	if n%100 < 11 || n%100 > 14 {
		switch n % 10 {
		case 1:
			return one
		case 2, 3, 4:
			return few
		}
	}
	return many
}
func stamp(raw, zone string) string {
	t, e := time.Parse(time.RFC3339, raw)
	if e != nil {
		return raw
	}
	loc, e := time.LoadLocation(zone)
	if e != nil {
		return raw
	}
	layout := "02.01 15:04"
	if t.Year() != time.Now().In(loc).Year() {
		layout = "02.01.2006 15:04"
	}
	return t.Format(layout)
}
func dayLabel(raw string) string {
	t, e := time.Parse(time.DateOnly, raw)
	if e != nil {
		return raw
	}
	return t.Format("02.01")
}
func (v view) KeyCount() int64 { return int64(len(v.Rows)) }
