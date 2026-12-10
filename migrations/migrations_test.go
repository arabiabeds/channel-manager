package migrations_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/arabiabeds/channel-manager/migrations"
)

var (
	lineComment = regexp.MustCompile(`--[^\n]*`)
	strLiteral  = regexp.MustCompile(`'(?:[^']|'')*'`)
	fkAction    = regexp.MustCompile(`(?i)\bON\s+(?:UPDATE|DELETE)\b`)
	// Statements that name a table, followed by the name.
	tableRef = regexp.MustCompile(`(?i)\b(?:TABLE(?:\s+IF\s+(?:NOT\s+)?EXISTS)?|REFERENCES|INSERT\s+INTO|UPDATE|DELETE\s+FROM|TRUNCATE|INDEX(?:\s+CONCURRENTLY)?(?:\s+IF\s+NOT\s+EXISTS)?\s+\S+\s+ON(?:\s+ONLY)?|INDEX\s+ON|SEQUENCE(?:\s+IF\s+(?:NOT\s+)?EXISTS)?|VIEW(?:\s+IF\s+(?:NOT\s+)?EXISTS)?)\s+("?[A-Za-z_][A-Za-z0-9_$."]*)`)
)

func TestMigrationFiles(t *testing.T) {
	files, err := filepath.Glob("*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no migrations/*.sql files")
	}
	for _, f := range files {
		t.Run(f, func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			src := string(b)
			if !strings.Contains(src, "-- +goose Up") {
				t.Error("missing -- +goose Up")
			}
			if !strings.Contains(src, "-- +goose Down") {
				t.Error("missing -- +goose Down")
			}
			if strings.Index(src, "-- +goose Down") < strings.Index(src, "-- +goose Up") {
				t.Error("-- +goose Down appears before -- +goose Up")
			}
			names, bad := tableNames(src)
			if len(names) == 0 {
				t.Error("no table names found; parser or file is wrong")
			}
			for _, n := range bad {
				t.Errorf("table %q is not qualified with channel_manager.", n)
			}

			// The file must be in the embedded FS the binary migrates from.
			if _, err := fs.Stat(migrations.FS, f); err != nil {
				t.Errorf("not embedded: %v", err)
			}
		})
	}
}

// tableNames returns every table name the SQL refers to and those of them
// not qualified with channel_manager.
func tableNames(src string) (all, unqualified []string) {
	code := strLiteral.ReplaceAllString(lineComment.ReplaceAllString(src, ""), "''")
	code = fkAction.ReplaceAllString(code, "")
	for _, m := range tableRef.FindAllStringSubmatch(code, -1) {
		name := strings.ToLower(strings.ReplaceAll(m[1], `"`, ""))
		all = append(all, name)
		if !strings.HasPrefix(name, "channel_manager.") {
			unqualified = append(unqualified, name)
		}
	}
	return all, unqualified
}

// TestTableNamesChecker makes sure the static check can actually fail.
func TestTableNamesChecker(t *testing.T) {
	src := `-- +goose Up
CREATE TABLE IF NOT EXISTS foo (id int REFERENCES channel_manager.bar ON DELETE CASCADE);
CREATE INDEX foo_idx ON public.foo (id);
ALTER TABLE "channel_manager"."baz" ADD COLUMN x text;
COMMENT ON TABLE channel_manager.qux IS 'mentions table nope';
INSERT INTO plain VALUES (1);
-- +goose Down
DROP TABLE channel_manager.foo;`
	_, bad := tableNames(src)
	want := []string{"foo", "public.foo", "plain"}
	if strings.Join(bad, ",") != strings.Join(want, ",") {
		t.Fatalf("unqualified = %v; want %v", bad, want)
	}
}
