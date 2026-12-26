package ai_test

import (
	"errors"
	"testing"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// The assistant needs its own switch and the master switch, per household.
func TestAssistantSetting(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		ctx := t.Context()
		e, other := newSettingsEnv(t, db, "home"), newSettingsEnv(t, db, "other")
		check := func(e *settingsEnv, want bool) {
			t.Helper()
			on, err := e.s.AssistantOn(ctx, e.sc)
			if err != nil || on != want {
				t.Errorf("AssistantOn = %v, %v; want %v", on, err, want)
			}
			if _, err := e.s.AssistantModel(ctx, e.sc); (err == nil) != want || (!want && !errors.Is(err, ai.ErrDisabled)) {
				t.Errorf("AssistantModel: %v; want %v", err, want)
			}
		}
		check(e, false)
		in := ai.SettingsInput{Enabled: true, Provider: ai.ProviderAnthropic, Model: "m", APIKey: "k"}
		if st := e.save(t, in); st.AllowAssistant {
			t.Error("on without being asked for")
		}
		check(e, false)
		in.AllowAssistant = true
		if st := e.save(t, in); !st.AllowAssistant {
			t.Error("not saved")
		}
		check(e, true)
		check(other, false)
		in.Enabled = false
		e.save(t, in)
		check(e, false)
	})
}

func TestErrorCodeOf(t *testing.T) {
	if code, detail := ai.ErrorCodeOf(&ai.ProviderError{Status: 401, Message: "bad key"}); code != ai.CodeProviderError || detail != "bad key" {
		t.Errorf("%s %q", code, detail)
	}
}
