//go:build unit

package service

import (
	"reflect"
	"testing"
)

func TestNormalizeGroupModelsListConfig_TrimsDedupesAndKeepsOrder(t *testing.T) {
	got := normalizeGroupModelsListConfig(GroupModelsListConfig{
		Enabled: true,
		Models:  []string{" gpt-5.1 ", "", "gpt-4o", "gpt-5.1", "  ", "gpt-4.1"},
	})
	want := GroupModelsListConfig{Enabled: true, Models: []string{"gpt-5.1", "gpt-4o", "gpt-4.1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestNormalizeGroupModelsListConfig_EmptyListStoredAsNil(t *testing.T) {
	for _, in := range []GroupModelsListConfig{
		{Enabled: true},
		{Enabled: true, Models: []string{}},
		{Enabled: true, Models: []string{"", "   "}},
	} {
		got := normalizeGroupModelsListConfig(in)
		if got.Models != nil {
			t.Fatalf("input %+v: models = %#v, want nil", in, got.Models)
		}
		if !got.Enabled {
			t.Fatalf("input %+v: enabled flag lost", in)
		}
	}
}

func TestGroupCustomModelsListEnabled(t *testing.T) {
	var nilGroup *Group
	cases := []struct {
		name  string
		group *Group
		want  bool
	}{
		{name: "nil group", group: nilGroup, want: false},
		{name: "default disabled", group: &Group{}, want: false},
		{name: "enabled without models", group: &Group{ModelsListConfig: GroupModelsListConfig{Enabled: true}}, want: false},
		{name: "models without enable flag", group: &Group{ModelsListConfig: GroupModelsListConfig{Models: []string{"gpt-4o"}}}, want: false},
		{name: "enabled with models", group: &Group{ModelsListConfig: GroupModelsListConfig{Enabled: true, Models: []string{"gpt-4o"}}}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.group.CustomModelsListEnabled(); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
