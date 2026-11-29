// SPDX-License-Identifier: MIT
// Copyright The Muster Authors

package provider_test

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"

	"github.com/muster-io/terraform-provider-muster/internal/provider"
)

// repo is the repository, seen from this package's directory, where go test runs; its names are slash-separated.
var repo = os.DirFS(filepath.Join("..", ".."))

const (
	secretsGuide  = "templates/guides/secrets.md.tmpl"
	pairsHeading  = "Every Secret, by resource"
	onceHeading   = "Every value shown once, by resource"
	excerptSource = "examples/complete/main.tf"
)

// secretEntry is a Secret pair, named by its sensitive attribute, or a value shown once, of one resource.
type secretEntry struct {
	resource  string
	attribute string
}

func (e secretEntry) String() string { return e.resource + " " + e.attribute }

// schemaSecrets walks the schema of every resource of the provider.
func schemaSecrets(t *testing.T) (pairs, once []secretEntry, problems []string) {
	t.Helper()
	ctx := t.Context()
	p := provider.New("test")()
	for _, newResource := range p.Resources(ctx) {
		r := newResource()
		meta := &resource.MetadataResponse{}
		r.Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "muster"}, meta)
		resp := &resource.SchemaResponse{}
		r.Schema(ctx, resource.SchemaRequest{}, resp)
		if len(resp.Schema.Blocks) > 0 {
			problems = append(problems, meta.TypeName+" has blocks, which docs_test.go does not walk")
		}
		walkSecrets(meta.TypeName, "", resp.Schema.Attributes, &pairs, &once, &problems)
	}
	return pairs, once, problems
}

// walkSecrets adds the Secret pairs among attrs and their nested attributes, under the dotted path prefix, the
// values shown once (sensitive attributes that only Muster sets) and a problem for every other sensitive or
// write-only attribute, such as a Secret that can be set in one way only (C-33.FR-10).
func walkSecrets(typeName, prefix string, attrs map[string]schema.Attribute, pairs, once *[]secretEntry,
	problems *[]string) {
	for _, name := range slices.Sorted(maps.Keys(attrs)) {
		a := attrs[name]
		full := prefix + name
		switch {
		case a.IsWriteOnly():
			base, isWO := strings.CutSuffix(name, "_wo")
			sensitive, hasSensitive := attrs[base]
			_, hasVersion := attrs[name+"_version"]
			if !isWO || !hasSensitive || !sensitive.IsSensitive() || sensitive.IsWriteOnly() || !hasVersion {
				*problems = append(*problems, fmt.Sprintf("%s: the write-only %s is not part of a Secret pair "+
					"<name>, <name>_wo and <name>_wo_version", typeName, full))
				continue
			}
			*pairs = append(*pairs, secretEntry{typeName, prefix + base})
		case a.IsSensitive():
			if wo, ok := attrs[name+"_wo"]; ok && wo.IsWriteOnly() {
				break
			}
			if a.IsComputed() && !a.IsOptional() && !a.IsRequired() {
				*once = append(*once, secretEntry{typeName, full})
				break
			}
			*problems = append(*problems, fmt.Sprintf("%s: the sensitive %s has no write-only %s_wo: a Secret "+
				"is set in two ways (C-33.FR-10), and a value shown once is set by Muster only", typeName, full, full))
		}
		switch v := a.(type) {
		case schema.SingleNestedAttribute:
			walkSecrets(typeName, full+".", v.Attributes, pairs, once, problems)
		case schema.ListNestedAttribute:
			walkSecrets(typeName, full+".", v.NestedObject.Attributes, pairs, once, problems)
		case schema.SetNestedAttribute:
			walkSecrets(typeName, full+".", v.NestedObject.Attributes, pairs, once, problems)
		case schema.MapNestedAttribute:
			walkSecrets(typeName, full+".", v.NestedObject.Attributes, pairs, once, problems)
		}
	}
}

// guideTables returns the rows of the tables under each "## " heading of a guide, without their header and
// separator rows, each row as its trimmed cells.
func guideTables(text string) map[string][][]string {
	tables := map[string][][]string{}
	heading := ""
	inTable := false
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if h, ok := strings.CutPrefix(line, "## "); ok {
			heading = h
		}
		if !strings.HasPrefix(line, "|") {
			inTable = false
			continue
		}
		if !inTable {
			inTable = true // the header row
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if strings.Trim(strings.Join(cells, ""), "-:") == "" {
			continue // the separator row
		}
		tables[heading] = append(tables[heading], cells)
	}
	return tables
}

func code(s string) string { return "`" + s + "`" }

// checkSecretsGuide returns a problem for every Secret pair and value shown once that the guide's tables lack, and
// for every row that names none of them.
func checkSecretsGuide(text string, pairs, once []secretEntry) []string {
	var problems []string
	tables := guideTables(text)
	for _, h := range []string{pairsHeading, onceHeading} {
		if len(tables[h]) == 0 {
			problems = append(problems, fmt.Sprintf("%s has no table under the heading %q", secretsGuide, h))
		}
	}
	listed := map[secretEntry]bool{}
	for _, row := range tables[pairsHeading] {
		if len(row) != 4 {
			problems = append(problems, fmt.Sprintf("%s: a row of %q has %d cells, not 4: %q", secretsGuide,
				pairsHeading, len(row), row))
			continue
		}
		e := secretEntry{strings.Trim(row[0], "`"), strings.Trim(row[2], "`")}
		if want := code(e.attribute+"_wo") + ", " + code(e.attribute+"_wo_version"); row[3] != want {
			problems = append(problems, fmt.Sprintf("%s: the row of %s names %s, not %s", secretsGuide, e, row[3],
				want))
		}
		listed[e] = true
	}
	for _, e := range pairs {
		if !listed[e] {
			problems = append(problems, fmt.Sprintf("%s lacks the Secret pair %s (%s, %s_wo and %s_wo_version) in "+
				"%q", secretsGuide, e, e.attribute, e.attribute, e.attribute, pairsHeading))
		}
		delete(listed, e)
	}
	for e := range listed {
		problems = append(problems, fmt.Sprintf("%s lists %s in %q, which is not a Secret pair of the schema",
			secretsGuide, e, pairsHeading))
	}

	listed = map[secretEntry]bool{}
	for _, row := range tables[onceHeading] {
		if len(row) != 3 {
			problems = append(problems, fmt.Sprintf("%s: a row of %q has %d cells, not 3: %q", secretsGuide,
				onceHeading, len(row), row))
			continue
		}
		listed[secretEntry{strings.Trim(row[0], "`"), strings.Trim(row[1], "`")}] = true
	}
	for _, e := range once {
		if !listed[e] {
			problems = append(problems, fmt.Sprintf("%s lacks the value shown once %s in %q", secretsGuide, e,
				onceHeading))
		}
		delete(listed, e)
	}
	for e := range listed {
		problems = append(problems, fmt.Sprintf("%s lists %s in %q, which is not a value shown once of the schema",
			secretsGuide, e, onceHeading))
	}
	slices.Sort(problems)
	return problems
}

func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	b, err := fs.ReadFile(repo, name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestSecretsGuide_listsEverySecret fails, naming it, on a Secret pair or a value shown once of the schema that the
// Secrets guide's tables lack, and on a row that names neither.
func TestSecretsGuide_listsEverySecret(t *testing.T) {
	pairs, once, problems := schemaSecrets(t)
	for _, p := range problems {
		t.Error(p)
	}
	if len(pairs) == 0 || len(once) == 0 {
		t.Fatalf("the walk found %d Secret pairs and %d values shown once", len(pairs), len(once))
	}
	for _, p := range checkSecretsGuide(readRepoFile(t, secretsGuide), pairs, once) {
		t.Error(p)
	}
}

func TestSecretsGuide_namesWhatItLacks(t *testing.T) {
	pairs, once, _ := schemaSecrets(t)
	guide := readRepoFile(t, secretsGuide)
	for _, tc := range []struct {
		name, drop, add, want string
	}{
		{
			name: "pair", drop: "| `muster_mattermost_connection` | the bot token |",
			want: "lacks the Secret pair muster_mattermost_connection bot_token",
		},
		{
			name: "nested pair", drop: "| `muster_organization` | the password of the Outgoing heartbeat's proxy |",
			want: "lacks the Secret pair muster_organization outgoing_heartbeat.proxy.password",
		},
		{
			name: "value shown once", drop: "| `muster_webhook_destination` | `signing_secret` |",
			want: "lacks the value shown once muster_webhook_destination signing_secret",
		},
		{
			name: "row of no Secret", add: "| `muster_team` | a name | `name` | `name_wo`, `name_wo_version` |",
			want: "lists muster_team name in",
		},
		{
			name: "row with another write-only attribute", drop: "| `muster_telegram_connection` | the bot token |",
			add:  "| `muster_telegram_connection` | the bot token | `bot_token` | `bot_token_wo` |",
			want: "the row of muster_telegram_connection bot_token names `bot_token_wo`",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lines []string
			for line := range strings.Lines(guide) {
				if tc.drop != "" && strings.HasPrefix(line, tc.drop) {
					if tc.add != "" {
						lines = append(lines, tc.add+"\n")
					}
					continue
				}
				lines = append(lines, line)
				if tc.drop == "" && tc.add != "" && strings.HasPrefix(line, "| `muster_organization` | the URL") {
					lines = append(lines, tc.add+"\n")
				}
			}
			edited := strings.Join(lines, "")
			if edited == guide {
				t.Fatal("the case changed nothing in the guide")
			}
			problems := checkSecretsGuide(edited, pairs, once)
			if len(problems) != 1 || !strings.Contains(problems[0], tc.want) {
				t.Fatalf("problems %q, want one with %q", problems, tc.want)
			}
		})
	}
	if got := checkSecretsGuide("# Secrets\n", pairs, once); !slices.ContainsFunc(got, func(p string) bool {
		return strings.Contains(p, "no table under the heading")
	}) {
		t.Fatalf("a guide without tables: %q", got)
	}
}

func TestWalkSecrets_namesAnUnpairedSecret(t *testing.T) {
	var pairs, once []secretEntry
	var problems []string
	walkSecrets("muster_example", "", map[string]schema.Attribute{
		"token": schema.StringAttribute{Optional: true, Sensitive: true},
		"nested": schema.SingleNestedAttribute{Optional: true, Attributes: map[string]schema.Attribute{
			"key_wo": schema.StringAttribute{Optional: true, Sensitive: true, WriteOnly: true},
		}},
		"pair":            schema.StringAttribute{Optional: true, Sensitive: true},
		"pair_wo":         schema.StringAttribute{Optional: true, Sensitive: true, WriteOnly: true},
		"pair_wo_version": schema.Int64Attribute{Optional: true},
		"made":            schema.StringAttribute{Computed: true, Sensitive: true},
	}, &pairs, &once, &problems)
	if want := []secretEntry{{"muster_example", "pair"}}; !slices.Equal(pairs, want) {
		t.Errorf("pairs %v, want %v", pairs, want)
	}
	if want := []secretEntry{{"muster_example", "made"}}; !slices.Equal(once, want) {
		t.Errorf("values shown once %v, want %v", once, want)
	}
	if len(problems) != 2 || !strings.Contains(problems[0], "write-only nested.key_wo") ||
		!strings.Contains(problems[1], "sensitive token has no write-only token_wo") {
		t.Errorf("problems %q", problems)
	}
}

// TestDocs_everyPageHasItsExampleAndImport checks the inputs and the output of tfplugindocs for every resource and
// data source: the example, the import of a resource, and both sections on its page.
func TestDocs_everyPageHasItsExampleAndImport(t *testing.T) {
	ctx := t.Context()
	p := provider.New("test")()
	page := func(dir, typeName string) string {
		return readRepoFile(t, path.Join("docs", dir, strings.TrimPrefix(typeName, "muster_")+".md"))
	}
	exists := func(name string) bool {
		_, err := fs.Stat(repo, name)
		return err == nil
	}
	for _, newResource := range p.Resources(ctx) {
		meta := &resource.MetadataResponse{}
		newResource().Metadata(ctx, resource.MetadataRequest{ProviderTypeName: "muster"}, meta)
		dir := path.Join("examples", "resources", meta.TypeName)
		if !exists(path.Join(dir, "resource.tf")) {
			t.Errorf("%s has no example %s", meta.TypeName, path.Join(dir, "resource.tf"))
		}
		if !exists(path.Join(dir, "import.sh")) && !exists(path.Join(dir, "import-by-string-id.tf")) {
			t.Errorf("%s has no import example in %s", meta.TypeName, dir)
		}
		text := page("resources", meta.TypeName)
		for _, section := range []string{"\n## Example Usage\n", "\n## Import\n"} {
			if !strings.Contains(text, section) {
				t.Errorf("the page of %s has no %q: run make docs", meta.TypeName, strings.TrimSpace(section))
			}
		}
	}
	for _, newDataSource := range p.DataSources(ctx) {
		meta := &datasource.MetadataResponse{}
		newDataSource().Metadata(ctx, datasource.MetadataRequest{ProviderTypeName: "muster"}, meta)
		example := path.Join("examples", "data-sources", meta.TypeName, "data-source.tf")
		if !exists(example) {
			t.Errorf("%s has no example %s", meta.TypeName, example)
		}
		if !strings.Contains(page("data-sources", meta.TypeName), "\n## Example Usage\n") {
			t.Errorf("the page of %s has no Example Usage: run make docs", meta.TypeName)
		}
	}
}

var excerpt = regexp.MustCompile("(?s)\\{\\{/\\* excerpt: (\\S+) \\*/ -\\}\\}\n```terraform\n(.*?\n)```")

// TestGuides_excerptsAreFromTheirExample checks that every code block of a guide marked as an excerpt of a file is a
// part of that file as it is, so that the guides keep up with the complete example.
func TestGuides_excerptsAreFromTheirExample(t *testing.T) {
	guides, err := fs.Glob(repo, "templates/guides/*.md.tmpl")
	if err != nil || len(guides) == 0 {
		t.Fatalf("no guides: %v", err)
	}
	found := 0
	for _, guide := range guides {
		for _, m := range excerpt.FindAllStringSubmatch(readRepoFile(t, guide), -1) {
			found++
			if m[1] != excerptSource {
				t.Errorf("%s: an excerpt of %s; the guides quote %s only", guide, m[1], excerptSource)
				continue
			}
			if !strings.Contains(readRepoFile(t, m[1]), m[2]) {
				first, _, _ := strings.Cut(m[2], "\n")
				t.Errorf("%s: the excerpt that starts with %q is not a part of %s as it is", guide, first, m[1])
			}
		}
	}
	if found == 0 {
		t.Fatalf("no excerpt of %s in the guides", excerptSource)
	}
}
