package opencode

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

func originTestClient(t *testing.T, messagesJSON string, cursorNext string) *Client {
	t.Helper()
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/session/ses_x/message" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			return
		}
		fmt.Fprintf(w, `{"data":%s,"cursor":{"next":%q}}`, messagesJSON, cursorNext)
	})
}

func TestUserOriginInput(t *testing.T) {
	cases := []struct {
		name       string
		thread     string
		messages   string
		cursorNext string
		want       bool
	}{
		{
			name:     "latest synthetic is safe",
			thread:   "cron:job",
			messages: `[{"id":"m1","type":"synthetic","text":"run"}]`,
		},
		{
			name:     "latest sidecar-marked user is safe",
			thread:   "telegram:10",
			messages: `[{"id":"m1","type":"user","text":"hi","metadata":{"acolyte":{"origin":"sidecar","thread":"telegram:10"}}}]`,
		},
		{
			name:     "unmarked user on cron is user-origin",
			thread:   "cron:job",
			messages: `[{"id":"m1","type":"user","text":"human typed"}]`,
			want:     true,
		},
		{
			name:     "unmarked user after marked sidecar prompt is human input",
			thread:   "telegram:10",
			messages: `[{"id":"m2","type":"user","text":"human typed"},{"id":"m1","type":"user","text":"sidecar","metadata":{"acolyte":{"origin":"sidecar"}}}]`,
			want:     true,
		},
		{
			name:     "legacy unmarked telegram input is tolerated when not truncated",
			thread:   "telegram:10",
			messages: `[{"id":"m1","type":"user","text":"legacy telegram"}]`,
		},
		{
			name:       "truncated history with unmarked input fails closed",
			thread:     "telegram:10",
			messages:   `[{"id":"m1","type":"user","text":"legacy telegram"}]`,
			cursorNext: "more",
			want:       true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.cursorNext != "" {
				origSize, origPages := messagePageSize, messageMaxPages
				t.Cleanup(func() { messagePageSize, messageMaxPages = origSize, origPages })
				messagePageSize = 1
				// Cursor always points to another page so the page cap hits.
				client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
					fmt.Fprintf(w, `{"data":%s,"cursor":{"next":"more"}}`, tc.messages)
				})
				got, err := client.userOriginInput(context.Background(), "ses_x", tc.thread)
				if err != nil {
					t.Fatalf("userOriginInput: %v", err)
				}
				if got != tc.want {
					t.Fatalf("userOriginInput = %v, want %v", got, tc.want)
				}
				return
			}
			client := originTestClient(t, tc.messages, "")
			got, err := client.userOriginInput(context.Background(), "ses_x", tc.thread)
			if err != nil {
				t.Fatalf("userOriginInput: %v", err)
			}
			if got != tc.want {
				t.Fatalf("userOriginInput = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUserOriginAfter(t *testing.T) {
	cases := []struct {
		name     string
		messages string
		want     bool
	}{
		{
			name:     "no later user input",
			messages: `[{"id":"m2","type":"assistant","content":[{"type":"text","text":"ok"}]},{"id":"m1","type":"synthetic","text":"run"}]`,
		},
		{
			name:     "unmarked user input after marker",
			messages: `[{"id":"m3","type":"assistant"},{"id":"m2","type":"user","text":"human"},{"id":"m1","type":"synthetic","text":"run"}]`,
			want:     true,
		},
		{
			name:     "sidecar-marked user input after marker is safe",
			messages: `[{"id":"m2","type":"user","text":"sidecar","metadata":{"acolyte":{"origin":"sidecar"}}},{"id":"m1","type":"synthetic","text":"run"}]`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/session/ses_x/message" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					return
				}
				fmt.Fprintf(w, `{"data":%s,"cursor":{"next":""}}`, tc.messages)
			})
			got, err := client.userOriginAfter(context.Background(), "ses_x", "m1")
			if err != nil {
				t.Fatalf("userOriginAfter: %v", err)
			}
			if got != tc.want {
				t.Fatalf("userOriginAfter = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUserOriginAfterTruncatedFailsClosed(t *testing.T) {
	origPages := messageMaxPages
	origSize := messagePageSize
	t.Cleanup(func() { messageMaxPages, messagePageSize = origPages, origSize })
	messageMaxPages = 1
	messagePageSize = 1
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":[{"id":"m9","type":"assistant"}],"cursor":{"next":"more"}}`)
	})
	got, err := client.userOriginAfter(context.Background(), "ses_x", "m1")
	if err != nil {
		t.Fatalf("userOriginAfter: %v", err)
	}
	if !got {
		t.Fatal("truncated history should fail closed (true)")
	}
}
