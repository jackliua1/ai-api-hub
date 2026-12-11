package admin_test

import (
	"context"
	"testing"

	"ai-api-hub/internal/apperr"
	adminsvc "ai-api-hub/internal/service/admin"
)

func TestChannelServiceRejectsInvalidProtocolsBeforeSealing(t *testing.T) {
	sealCalls := 0
	svc := adminsvc.NewChannelService(nil, nil, nil, nil, func(string) (string, error) {
		sealCalls++
		return "sealed", nil
	})
	for _, value := range []string{"unknown", "openaicompat", "inherit", "RESPONSES", " responses ", " "} {
		t.Run(value, func(t *testing.T) {
			in := adminsvc.ChannelInput{
				Name: "Channel", ProviderID: 1, BaseURL: "http://127.0.0.1", APIKey: "test-key", Protocol: value,
			}
			if _, err := svc.Create(context.Background(), 1, in); !apperr.HasCode(err, apperr.CodeMissingParam) {
				t.Errorf("Create protocol %q error = %v, want parameter error", value, err)
			}
			if _, err := svc.Update(context.Background(), 1, 1, in); !apperr.HasCode(err, apperr.CodeMissingParam) {
				t.Errorf("Update protocol %q error = %v, want parameter error", value, err)
			}
		})
	}
	if sealCalls != 0 {
		t.Errorf("invalid protocols sealed %d keys, want no side effects", sealCalls)
	}
}
