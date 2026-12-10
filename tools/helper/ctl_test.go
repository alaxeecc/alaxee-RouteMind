package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadBoundedControllerBodyDetectsOversizeInsteadOfAcceptingTruncation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		max     int64
		want    string
		wantErr bool
	}{
		{name: "at limit", body: "1234", max: 4, want: "1234"},
		{name: "over limit", body: "12345", max: 4, wantErr: true},
		{name: "empty at zero limit", body: "", max: 0, want: ""},
		{name: "non-empty at zero limit", body: "x", max: 0, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readBoundedControllerBody(strings.NewReader(tc.body), tc.max)
			if (err != nil) != tc.wantErr {
				t.Fatalf("readBoundedControllerBody() error = %v, wantErr %v", err, tc.wantErr)
			}
			if !tc.wantErr && string(got) != tc.want {
				t.Fatalf("readBoundedControllerBody() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBaseProxiesRequiresOneCompleteJSONObject(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		wantErr bool
	}{
		{name: "trailing whitespace is allowed", body: `{"proxies":{"node":{}}} ` + "\n\t"},
		{name: "trailing garbage is rejected", body: `{"proxies":{"RM-覆写版本-24":{}}} trailing`, wantErr: true},
		{name: "second JSON value is rejected", body: `{"proxies":{"RM-覆写版本-24":{}}}{"proxies":{}}`, wantErr: true},
		{name: "null proxy entry is rejected", body: `{"proxies":{"RM-覆写版本-24":null}}`, wantErr: true},
		{name: "null proxy map is rejected", body: `{"proxies":null}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/proxies" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			proxies, err := newHTTPCtl(server.URL, "").BaseProxies()
			if (err != nil) != tc.wantErr {
				t.Fatalf("BaseProxies() error = %v, wantErr %v", err, tc.wantErr)
			}
			if !tc.wantErr && len(proxies) != 1 {
				t.Fatalf("BaseProxies() returned %v, want one proxy", proxies)
			}
		})
	}
}
