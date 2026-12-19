package catalog

import (
	"sort"
	"strings"
)

// Search returns case-insensitive substring matches, ranked by relevance. Every
// whitespace-separated query term must match name, category, a keyword, or
// description; terms may match different fields. Name matches outrank metadata,
// which outranks description matches. Ties sort by name, then path. Empty queries
// return no hits. Search neither reads files nor changes the input slice.
func Search(skills []Skill, query string) []Skill {
	terms := strings.Fields(strings.ToLower(query))
	if len(terms) == 0 {
		return nil
	}
	// Repeated terms should not inflate relevance or repeat matching work.
	seen := make(map[string]bool, len(terms))
	unique := terms[:0]
	for _, term := range terms {
		if !seen[term] {
			unique = append(unique, term)
			seen[term] = true
		}
	}
	terms = unique
	phrase := strings.Join(terms, " ")
	type hit struct {
		skill Skill
		score int
	}
	var hits []hit
	for _, skill := range skills {
		name := strings.ToLower(skill.Name)
		category := strings.ToLower(skill.Meta.Category)
		description := strings.ToLower(skill.Description)
		keywords := make([]string, len(skill.Meta.Keywords))
		for i, keyword := range skill.Meta.Keywords {
			keywords[i] = strings.ToLower(keyword)
		}
		score := 0
		matches := true
		for _, term := range terms {
			best := matchScore(name, term, 120)
			best = max(best, matchScore(category, term, 60))
			for _, keyword := range keywords {
				best = max(best, matchScore(keyword, term, 70))
			}
			if strings.Contains(description, term) {
				best = max(best, 10)
			}
			if best == 0 {
				matches = false
				break
			}
			score += best
		}
		if !matches {
			continue
		}
		if name == phrase {
			score += 200
		} else if strings.HasPrefix(name, phrase) {
			score += 50
		}
		hits = append(hits, hit{skill: skill, score: score})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		if hits[i].skill.Name != hits[j].skill.Name {
			return hits[i].skill.Name < hits[j].skill.Name
		}
		return hits[i].skill.Path < hits[j].skill.Path
	})
	results := make([]Skill, len(hits))
	for i, hit := range hits {
		results[i] = hit.skill
	}
	return results
}

func matchScore(field, term string, weight int) int {
	switch {
	case field == term:
		return weight
	case strings.HasPrefix(field, term):
		return weight - 10
	case strings.Contains(field, term):
		return weight - 20
	default:
		return 0
	}
}
