package apiv1

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coreydaley/messagepit/internal/storage"
)

func TestCaptureInbox(t *testing.T) {
	if err := storage.InitDB(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(storage.Close)

	t.Run("email preserves recipients and attachment", func(t *testing.T) {
		var compressed bytes.Buffer
		gz := gzip.NewWriter(&compressed)
		if _, err := gz.Write([]byte("example payload")); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		payload := captureEmail{
			FromEmail: "sender@example.invalid",
			To:        "first@example.invalid, second@example.invalid",
			Cc:        "copy@example.invalid",
			Subject:   "Capture test",
			Content:   "<p>Hello</p>",
			Attachments: []captureAttachment{{
				Name: "sample.txt", Content: base64.StdEncoding.EncodeToString(compressed.Bytes()),
			}},
		}
		response := callCapture(t, CaptureEmailHandler, payload)
		var result captureEmailResponse
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusOK || !result.Success {
			t.Fatalf("capture failed: %d %s", response.Code, response.Body.String())
		}
		raw, err := storage.GetMessageRaw(result.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, expected := range []string{payload.Subject, "first@example.invalid", "second@example.invalid", "copy@example.invalid", "sample.txt"} {
			if !strings.Contains(string(raw), expected) {
				t.Errorf("missing %q in captured message", expected)
			}
		}
	})

	t.Run("sms validates the entire batch", func(t *testing.T) {
		invalid := callCapture(t, CaptureSMSHandler, captureSMS{Phone: "+12025550101,invalid", Message: "Invalid test"})
		if invalid.Code != http.StatusBadRequest {
			t.Fatalf("expected bad request, got %d", invalid.Code)
		}
		messages, err := storage.ListSMS(0, 10)
		if err != nil || len(messages) != 0 {
			t.Fatalf("invalid batch persisted %d messages, error %v", len(messages), err)
		}
	})

	t.Run("sms stores one message per recipient", func(t *testing.T) {
		response := callCapture(t, CaptureSMSHandler, captureSMS{
			Phone: "+12025550101, +12025550102", Message: "Example message",
		})
		var result captureSMSResponse
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusOK || result.Result != "success" || len(result.IDs) != 2 {
			t.Fatalf("capture failed: %d %s", response.Code, response.Body.String())
		}
		for i, to := range []string{"+12025550101", "+12025550102"} {
			sms, err := storage.GetSMS(result.IDs[i])
			if err != nil || sms.To != to || sms.Body != "Example message" {
				t.Fatalf("unexpected SMS for %s: %v", to, err)
			}
		}
	})
}

func callCapture(t *testing.T, handler http.HandlerFunc, payload any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
