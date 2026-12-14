package library

import (
	"strings"
	"testing"
)

func TestImportPreservesCollectionIdentity(t *testing.T) {
	const body = `{"protocol":"trojan","settings":{"address":"test.example","port":443}}`
	const path = "/fixtures/nodes.json"
	// IDs from the existing store format. Reimport must replace the collection
	// without invalidating the previously verified profile.
	for _, tt := range []struct {
		source    string
		opts      ImportOptions
		group, id string
	}{
		{"", ImportOptions{}, "Imported", "483148cafc29c2dc"},
		{path, ImportOptions{Group: "nodes.json"}, "nodes.json", "a857714e27c7c045"},
		{path, ImportOptions{Group: "Office", Named: true}, "Office", "48e8dab1832bb3df"},
	} {
		t.Run(tt.group, func(t *testing.T) {
			dir := t.TempDir()
			for attempt := range 2 {
				result, err := Import(t.Context(), dir, tt.source, strings.NewReader(body), tt.opts)
				if err != nil || result.Group != tt.group || result.Profiles != 1 {
					t.Fatalf("import: %+v, %v", result, err)
				}
				ps, err := LoadProfiles(dir)
				if err != nil || len(ps) != 1 || ps[0].CollectionID != tt.id || ps[0].Refreshable {
					t.Fatalf("expected one static profile in collection %s, error %v", tt.id, err)
				}
				if attempt == 0 {
					if err := RememberProfile(dir, ps[0]); err != nil {
						t.Fatal(err)
					}
				} else if index, err := RecentProfile(dir, ps); err != nil || index != 0 {
					t.Fatalf("recent profile: %d, %v", index, err)
				}
			}
		})
	}
}
