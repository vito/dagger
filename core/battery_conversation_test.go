package core

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestBatteryRecordingOnly(t *testing.T) {
	t.Setenv("_DAGGER_BATTERY_DIR", t.TempDir())
	m := &LLM{model: "recording/W10="}
	endpoint, err := m.Endpoint(t.Context())
	require.NoError(t, err)
	require.IsType(t, (*RecordedResponseProvider)(nil), endpoint.Client)
	m.provider = "openai"
	_, err = m.Endpoint(t.Context())
	require.Error(t, err)
	m.provider = ""
	m.model = "recording/invalid"
	_, err = m.Endpoint(t.Context())
	require.Error(t, err)
	m.model = "live-model"
	_, err = m.Endpoint(t.Context())
	require.Error(t, err)
}
