package panel

import (
	"context"
	"net/http"
	"testing"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

// delBackend stubs only Delete.
type delBackend struct {
	Backend
	err error
	ids []string
}

func (b *delBackend) Delete(_ context.Context, id string) error {
	b.ids = append(b.ids, id)
	return b.err
}

func TestDeleteMachineEndpoint(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"ok", nil, http.StatusOK},
		{"unknown", fleet.ErrUnknown, http.StatusNotFound},
		{"not decommissioned", fleet.ErrNotDeletable, http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			be := &delBackend{err: tc.err}
			srv := ctlServer(t, be)
			code, body := postJSON(t, srv.URL+"/api/machines/m9/delete", "application/json", `{}`)
			if code != tc.want {
				t.Fatalf("status = %d (%s), want %d", code, body, tc.want)
			}
			if len(be.ids) != 1 || be.ids[0] != "m9" {
				t.Fatalf("Delete called with %v", be.ids)
			}
			if tc.err == nil && body != "{\"deleted\":\"m9\"}\n" {
				t.Fatalf("body = %q", body)
			}
		})
	}
	// A non-JSON request is rejected before reaching the backend.
	be := &delBackend{}
	srv := ctlServer(t, be)
	if code, _ := postJSON(t, srv.URL+"/api/machines/m9/delete", "text/plain", ``); code != http.StatusUnsupportedMediaType || len(be.ids) != 0 {
		t.Fatalf("non-JSON delete: status %d, calls %v", code, be.ids)
	}
}
