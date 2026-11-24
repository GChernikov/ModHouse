//go:build integration

package rules

import (
	"strings"
	"testing"

	"github.com/gchernikov/modhouse/internal/chtest"
)

// TestStreamSettingNames: the settings rule stream_errors reads are settings of their
// engine on every release of the matrix. The server checks the names of the settings
// before it connects to a broker: a real one fails later, or not at all, a misspelled
// one is UNKNOWN_SETTING.
func TestStreamSettingNames(t *testing.T) {
	t.Parallel()
	env := chtest.LoadEnv(t)
	db := chtest.Database(t, env)
	engines := map[string]string{
		"Kafka": "Kafka SETTINGS kafka_broker_list = 'k:9092', kafka_topic_list = 't', kafka_group_name = 'g', " +
			"kafka_format = 'JSONEachRow'",
		"RabbitMQ": "RabbitMQ SETTINGS rabbitmq_host_port = 'h:5672', rabbitmq_exchange_name = 'e', " +
			"rabbitmq_format = 'JSONEachRow'",
		"NATS":    "NATS SETTINGS nats_url = 'h:4222', nats_subjects = 's', nats_format = 'JSONEachRow'",
		"FileLog": "FileLog('modhouse_stream_settings', 'JSONEachRow') SETTINGS poll_timeout_ms = 1000",
	}
	unknown := func(engine, setting, value string) bool {
		_, err := db.ExecContext(t.Context(), "CREATE TABLE t_"+strings.ToLower(engine)+"_"+setting+
			" (a UInt8) ENGINE = "+engines[engine]+", "+setting+" = "+value)

		return err != nil && strings.Contains(err.Error(), "Unknown setting")
	}
	check := func(engine, setting, value string) {
		if unknown(engine, setting, value) {
			t.Errorf("%s: %s is not a setting of the engine", engine, setting)
		}
		if !unknown(engine, setting+"_x", value) {
			t.Errorf("%s: a misspelled setting %s_x is not refused", engine, setting)
		}
	}
	for engine, setting := range errorModes {
		check(engine, setting, "'stream'")
	}
	for engine, setting := range skipBroken {
		check(engine, setting, "1")
	}
	if !unknown("FileLog", "skip_broken_messages", "1") {
		t.Error("FileLog has skip_broken_messages: add it to skipBroken")
	}
}
