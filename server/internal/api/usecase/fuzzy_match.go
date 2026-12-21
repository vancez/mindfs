package usecase

import (
	"strings"
	"unicode"
)

const (
	fuzzyScoreMatch          = 16
	fuzzyBonusConsecutive    = 16
	fuzzyBonusPathBoundary   = 16
	fuzzyBonusWordBoundary   = 12
	fuzzyBonusCamelBoundary  = 12
	fuzzyBonusBasenameMatch  = 24
	fuzzyPenaltyGapStart     = -3
	fuzzyPenaltyGapExtension = -1
	fuzzyMaxDPWork           = 60000
)

// fuzzyMatchPath matches a file path against an fzf-style query (space-separated
// case-insensitive subsequence terms). Returns (score, matched).
func fuzzyMatchPath(path, query string) (int, bool) {
	terms := strings.Fields(strings.TrimSpace(query))
	if len(terms) == 0 {
		return 0, true
	}
	runes := []rune(path)
	lower := make([]rune, len(runes))
	for i, r := range runes {
		lower[i] = unicode.ToLower(r)
	}
	baseStart := 0
	for i := len(runes) - 1; i >= 0; i-- {
		if runes[i] == '/' || runes[i] == '\\' {
			baseStart = i + 1
			break
		}
	}

	totalScore := 0
	for _, rawTerm := range terms {
		term := []rune(strings.ToLower(rawTerm))
		bestScore, ok := fuzzyMatchTermRunes(runes, lower, term)
		if !ok {
			return 0, false
		}
		if baseStart == 0 {
			bestScore += fuzzyBonusBasenameMatch
		} else if baseStart < len(runes) {
			if baseScore, baseOK := fuzzyMatchTermRunes(runes[baseStart:], lower[baseStart:], term); baseOK {
				candidateScore := baseScore + fuzzyBonusBasenameMatch
				if candidateScore > bestScore {
					bestScore = candidateScore
				}
			}
		}
		totalScore += bestScore
	}
	return totalScore, true
}

func fuzzyBoundaryBonus(runes []rune, idx int) int {
	if idx == 0 {
		return fuzzyBonusPathBoundary
	}
	prev := runes[idx-1]
	if prev == '/' || prev == '\\' {
		return fuzzyBonusPathBoundary
	}
	if prev == '-' || prev == '_' || prev == '.' || unicode.IsSpace(prev) {
		return fuzzyBonusWordBoundary
	}
	if unicode.IsLower(prev) && unicode.IsUpper(runes[idx]) {
		return fuzzyBonusCamelBoundary
	}
	return 0
}

func fuzzySubsequenceQuickCheck(lowerText, lowerTerm []rune) bool {
	if len(lowerTerm) == 0 {
		return true
	}
	if len(lowerTerm) > len(lowerText) {
		return false
	}
	ti := 0
	for _, r := range lowerText {
		if r == lowerTerm[ti] {
			ti++
			if ti == len(lowerTerm) {
				return true
			}
		}
	}
	return false
}

func fuzzyMatchTermRunes(runes, lowerText, lowerTerm []rune) (int, bool) {
	m := len(lowerTerm)
	n := len(lowerText)
	if m == 0 {
		return 0, true
	}
	if !fuzzySubsequenceQuickCheck(lowerText, lowerTerm) {
		return 0, false
	}
	if m*n > fuzzyMaxDPWork {
		return fuzzyMatchGreedy(runes, lowerText, lowerTerm)
	}

	bonuses := make([]int, n)
	for j := 0; j < n; j++ {
		bonuses[j] = fuzzyBoundaryBonus(runes, j)
	}

	const negInf = -1 << 28
	prevMatch := make([]int, n)
	prevBest := make([]int, n)
	currMatch := make([]int, n)
	currBest := make([]int, n)

	// Row 0
	bestSoFar := negInf
	for j := 0; j < n; j++ {
		if lowerText[j] == lowerTerm[0] {
			score := fuzzyScoreMatch + bonuses[j]
			prevMatch[j] = score
			if score > bestSoFar {
				bestSoFar = score
			}
		} else {
			prevMatch[j] = negInf
		}
		if bestSoFar > negInf && lowerText[j] != lowerTerm[0] {
			// Gap extension penalty is only applied between matched characters.
		}
		prevBest[j] = bestSoFar
	}
	if bestSoFar == negInf {
		return 0, false
	}

	// Rows 1..m-1
	// prevGap[j] stores the best score for matching term[0..i-1] ending at some k <= j,
	// already including the gap penalty up to position j (so matching at j+1 pays no extra gap).
	prevGap := make([]int, n)
	for j := 0; j < n; j++ {
		if j == 0 {
			if prevMatch[0] > negInf {
				prevGap[0] = prevMatch[0] + fuzzyPenaltyGapStart
			} else {
				prevGap[0] = negInf
			}
			continue
		}
		best := negInf
		if prevGap[j-1] > negInf {
			best = prevGap[j-1] + fuzzyPenaltyGapExtension
		}
		if prevMatch[j] > negInf {
			withGap := prevMatch[j] + fuzzyPenaltyGapStart
			if withGap > best {
				best = withGap
			}
		}
		prevGap[j] = best
	}

	currGap := make([]int, n)
	for i := 1; i < m; i++ {
		rowBest := negInf
		for j := 0; j < n; j++ {
			currMatch[j] = negInf
			if j >= i && lowerText[j] == lowerTerm[i] {
				best := negInf
				// Consecutive match from (i-1, j-1)
				if prevMatch[j-1] > negInf {
					consecBonus := fuzzyBonusConsecutive
					if bonuses[j] > consecBonus {
						consecBonus = bonuses[j]
					}
					cand := prevMatch[j-1] + fuzzyScoreMatch + consecBonus
					if cand > best {
						best = cand
					}
				}
				// Non-consecutive match with gap from some k <= j-2
				if j >= 2 && prevGap[j-2] > negInf {
					cand := prevGap[j-2] + fuzzyScoreMatch + bonuses[j]
					if cand > best {
						best = cand
					}
				}
				currMatch[j] = best
				if best > rowBest {
					rowBest = best
				}
			}
			currBest[j] = rowBest
		}
		if rowBest == negInf {
			return 0, false
		}
		for j := 0; j < n; j++ {
			if j == 0 {
				if currMatch[0] > negInf {
					currGap[0] = currMatch[0] + fuzzyPenaltyGapStart
				} else {
					currGap[0] = negInf
				}
				continue
			}
			best := negInf
			if currGap[j-1] > negInf {
				best = currGap[j-1] + fuzzyPenaltyGapExtension
			}
			if currMatch[j] > negInf {
				withGap := currMatch[j] + fuzzyPenaltyGapStart
				if withGap > best {
					best = withGap
				}
			}
			currGap[j] = best
		}
		prevMatch, currMatch = currMatch, prevMatch
		prevBest, currBest = currBest, prevBest
		prevGap, currGap = currGap, prevGap
	}

	finalScore := prevBest[n-1]
	if finalScore == negInf {
		return 0, false
	}
	return finalScore, true
}

func fuzzyMatchGreedy(runes, lowerText, lowerTerm []rune) (int, bool) {
	score := 0
	prevIdx := -1
	ti := 0
	for j, r := range lowerText {
		if r != lowerTerm[ti] {
			continue
		}
		bonus := fuzzyBoundaryBonus(runes, j)
		if prevIdx >= 0 {
			gap := j - prevIdx - 1
			if gap == 0 {
				if fuzzyBonusConsecutive > bonus {
					bonus = fuzzyBonusConsecutive
				}
			} else {
				score += fuzzyPenaltyGapStart + (gap-1)*fuzzyPenaltyGapExtension
			}
		}
		score += fuzzyScoreMatch + bonus
		prevIdx = j
		ti++
		if ti == len(lowerTerm) {
			return score, true
		}
	}
	return 0, false
}
