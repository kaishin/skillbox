package catalog

import (
	"fmt"
	"reflect"
	"testing"
)

func TestSearchRankingAndMatchingFields(t *testing.T) {
	skills := []Skill{
		{Name: "description-hit", Description: "Use git for version control."},
		{Name: "category-hit", Meta: Meta{Category: "Git"}},
		{Name: "keyword-hit", Meta: Meta{Keywords: []string{"GIT", "version control"}}},
		{Name: "legit-tools"},
		{Name: "git-tools"},
		{Name: "git"},
		{Name: "unrelated", Description: "Nothing relevant.", Path: "/git/SKILL.md", Meta: Meta{PinWhen: []string{"git"}}},
	}
	original := append([]Skill(nil), skills...)
	got := Search(skills, "  GiT\t")
	want := []string{"git", "git-tools", "legit-tools", "keyword-hit", "category-hit", "description-hit"}
	if !reflect.DeepEqual(skillNames(got), want) {
		t.Fatalf("ranked names: got %v want %v", skillNames(got), want)
	}
	if !reflect.DeepEqual(skills, original) {
		t.Fatal("Search changed its input")
	}
	if !reflect.DeepEqual(got[3], skills[2]) {
		t.Fatal("Search did not preserve the complete Skill value")
	}
}

func TestSearchAllTermsMaySpanFields(t *testing.T) {
	skills := []Skill{
		{Name: "swift-build", Description: "Build apps", Meta: Meta{Category: "Apple", Keywords: []string{"simulator", "iOS"}}},
		{Name: "swift-server", Description: "Build services", Meta: Meta{Category: "Backend"}},
		{Name: "python-build", Description: "Build apps", Meta: Meta{Category: "Apple", Keywords: []string{"simulator"}}},
	}
	for _, query := range []string{"SWIFT apple", "swift simulator build", "swift ios", "apple swift simulator"} {
		if got := skillNames(Search(skills, query)); !reflect.DeepEqual(got, []string{"swift-build"}) {
			t.Errorf("Search(%q): %v", query, got)
		}
	}
	if got := Search(skills, "swift missing"); len(got) != 0 {
		t.Fatalf("nonmatching terms returned hits: %v", got)
	}
	if !reflect.DeepEqual(Search(skills, "swift swift"), Search(skills, "swift")) {
		t.Fatal("repeated query terms changed results")
	}
}

func TestSearchEmptyQueriesAndNoHits(t *testing.T) {
	skills := []Skill{{Name: "alpha", Description: "A skill"}}
	for _, query := range []string{"", " \t\n ", "missing"} {
		if got := Search(skills, query); len(got) != 0 {
			t.Errorf("Search(%q): %v", query, got)
		}
	}
	if got := Search(nil, "alpha"); len(got) != 0 {
		t.Fatalf("nil catalog: %v", got)
	}
}

func TestSearchDeterministicTiesAndUnicode(t *testing.T) {
	skills := []Skill{
		{Name: "zeta", Description: "CAFÉ tools"},
		{Name: "alpha", Path: "/b/SKILL.md", Description: "café tools"},
		{Name: "alpha", Path: "/a/SKILL.md", Description: "café tools"},
	}
	got := Search(skills, "Café")
	if len(got) != 3 || got[0].Path != "/a/SKILL.md" || got[1].Path != "/b/SKILL.md" || got[2].Name != "zeta" {
		t.Fatalf("tie order: %+v", got)
	}
}

func TestSearchSkillNamesWithPunctuationAndPhrasePreference(t *testing.T) {
	skills := []Skill{
		{Name: "other", Description: "git commit"},
		{Name: "commit-git"},
		{Name: "git commit tools"},
		{Name: "git commit"},
		{Name: "git-commit"},
	}
	if got := skillNames(Search(skills, "git commit")); !reflect.DeepEqual(got, []string{"git commit", "git commit tools", "commit-git", "git-commit", "other"}) {
		t.Fatalf("phrase ranking: %v", got)
	}
	if got := skillNames(Search(skills, "git-comm")); !reflect.DeepEqual(got, []string{"git-commit"}) {
		t.Fatalf("punctuated substring: %v", got)
	}
}

func BenchmarkSearch(b *testing.B) {
	skills := make([]Skill, 1000)
	for i := range skills {
		skills[i] = Skill{
			Name: fmt.Sprintf("skill-%04d", i), Description: "Build and test local applications with offline tools.",
			Meta: Meta{Category: "development", Keywords: []string{"build", "test", "offline"}},
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Search(skills, "skill-00 offline")
	}
}
