package compute

import (
	"reflect"
	"testing"
)

func TestExtraSettingsFromEnv(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []SettingsEntry
	}{
		{"пусто — нулевая дельта", "", nil},
		{"одна настройка с vartype",
			"max_replication_apply_lag=64:integer",
			[]SettingsEntry{{Name: "max_replication_apply_lag", Value: "64", Vartype: "integer"}}},
		{"несколько; дефолтный vartype string",
			"max_replication_apply_lag=64:integer;application_name=d5",
			[]SettingsEntry{
				{Name: "max_replication_apply_lag", Value: "64", Vartype: "integer"},
				{Name: "application_name", Value: "d5", Vartype: "string"},
			}},
		{"кривой элемент пропускается, остальные живут",
			"junk;ok=1:integer",
			[]SettingsEntry{{Name: "ok", Value: "1", Vartype: "integer"}}},
		{"значение с '=' сохраняется целиком",
			"search_path=a=b",
			[]SettingsEntry{{Name: "search_path", Value: "a=b", Vartype: "string"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extraSettingsFromEnv(tc.raw)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("extraSettingsFromEnv(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestBuildPostgresSettingsNoEnvUnchanged(t *testing.T) {
	t.Setenv("CP_EXTRA_PG_SETTINGS", "")
	base := buildPostgresSettings("c", "t", "tl")
	for _, s := range base {
		if s.Name == "max_replication_apply_lag" {
			t.Error("backpressure-GUC не должен присутствовать без env")
		}
	}
	t.Setenv("CP_EXTRA_PG_SETTINGS", "max_replication_apply_lag=64:integer")
	with := buildPostgresSettings("c", "t", "tl")
	if len(with) != len(base)+1 {
		t.Errorf("ожидалась ровно +1 настройка, было %d стало %d", len(base), len(with))
	}
	last := with[len(with)-1]
	if last.Name != "max_replication_apply_lag" || last.Value != "64" || last.Vartype != "integer" {
		t.Errorf("неожиданный хвост: %+v", last)
	}
}
