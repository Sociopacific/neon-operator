package controller

import "testing"

func TestResolveComputeImage(t *testing.T) {
	cases := []struct {
		name     string
		template string
		pg       int
		want     string
		wantErr  bool
	}{
		{"happy default template", "neondatabase/compute-node-v%d", 17, "neondatabase/compute-node-v17", false},
		{"own-build pinned template", "localhost:5000/neon-compute-node-v%d:8f60b04", 17, "localhost:5000/neon-compute-node-v17:8f60b04", false},
		{"no %d verb", "neondatabase/compute-node-v17", 17, "", true},
		{"two %d verbs", "img-v%d-%d", 17, "", true},
		{"foreign % verb", "img-v%d-%s", 17, "", true},
		{"empty template", "", 17, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveComputeImage(tc.template, tc.pg)
			if tc.wantErr != (err != nil) {
				t.Fatalf("wantErr=%v, got err=%v", tc.wantErr, err)
			}
			if !tc.wantErr && got != tc.want {
				t.Fatalf("want %q, got %q", tc.want, got)
			}
		})
	}
}
