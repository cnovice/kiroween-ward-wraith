package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeDemo struct{ running bool }

func (f *fakeDemo) StartDemo() bool {
	if f.running {
		return false
	}
	f.running = true
	return true
}
func (f *fakeDemo) DemoRunning() bool { return f.running }

func TestDemoStartRoute(t *testing.T) {
	d := &fakeDemo{}
	s, err := New(WithDemoControl(d))
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	do := func(method string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, "/demo/start", nil))
		return rec
	}
	if c := do(http.MethodGet).Code; c != http.StatusMethodNotAllowed {
		t.Errorf("GET = %d, want 405", c)
	}
	if c := do(http.MethodPost).Code; c != http.StatusAccepted {
		t.Errorf("first POST = %d, want 202", c)
	}
	if c := do(http.MethodPost).Code; c != http.StatusConflict {
		t.Errorf("second POST = %d, want 409", c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `id="demo-start" disabled`) {
		t.Errorf("button should render disabled while running")
	}
	d.running = false
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if b := rec.Body.String(); !strings.Contains(b, `id="demo-start"`) || strings.Contains(b, `id="demo-start" disabled`) {
		t.Errorf("button should render enabled when idle")
	}
}

func TestDemoStartRouteUnwired(t *testing.T) {
	s, err := New()
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/demo/start", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("unwired POST = %d, want 503", rec.Code)
	}
}
