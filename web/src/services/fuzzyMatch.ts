const SCORE_MATCH = 16;
const BONUS_CONSECUTIVE = 16;
const BONUS_PATH_BOUNDARY = 16;
const BONUS_WORD_BOUNDARY = 12;
const BONUS_CAMEL_BOUNDARY = 12;
const BONUS_BASENAME_MATCH = 24;
const PENALTY_GAP_START = -3;
const PENALTY_GAP_EXTENSION = -1;
const MAX_DP_WORK = 60000;

export type FuzzyMatchResult = {
  score: number;
  /** Matched UTF-16 code-unit indices in the original text (sorted, unique). */
  indices: number[];
};

export type ProjectSearchResult = {
  rootId: string;
  query: string;
  files: string[];
};

export type MatchedProjectFile = {
  filePath: string;
  fileName: string;
  dirPath: string;
  nameIndices: number[];
  dirIndices: number[];
};

export function isCurrentProjectSearchResult(
  result: ProjectSearchResult | null,
  rootId: string | null | undefined,
  query: string,
): boolean {
  return (
    !!result &&
    !!rootId &&
    !!query &&
    result.rootId === rootId &&
    result.query === query
  );
}

export function buildMatchedProjectFiles(
  files: readonly string[],
  query: string,
): MatchedProjectFile[] {
  const matched: MatchedProjectFile[] = [];
  for (const filePath of files) {
    const match = fuzzyMatch(filePath, query);
    if (!match) continue;
    const slashIdx = filePath.lastIndexOf("/");
    const fileName = slashIdx >= 0 ? filePath.slice(slashIdx + 1) : filePath;
    const dirPath = slashIdx >= 0 ? filePath.slice(0, slashIdx) : "";
    const allIndices = match.indices;
    const nameIndices =
      slashIdx >= 0
        ? allIndices
            .filter((idx) => idx > slashIdx)
            .map((idx) => idx - (slashIdx + 1))
        : allIndices;
    const dirIndices =
      slashIdx >= 0 ? allIndices.filter((idx) => idx < slashIdx) : [];
    matched.push({
      filePath,
      fileName,
      dirPath,
      nameIndices,
      dirIndices,
    });
  }
  return matched;
}

function isLowerChar(ch: string): boolean {
  const lower = ch.toLowerCase();
  const upper = ch.toUpperCase();
  return ch === lower && lower !== upper;
}

function isUpperChar(ch: string): boolean {
  const lower = ch.toLowerCase();
  const upper = ch.toUpperCase();
  return ch === upper && lower !== upper;
}

function boundaryBonus(chars: string[], idx: number): number {
  if (idx === 0) return BONUS_PATH_BOUNDARY;
  const prev = chars[idx - 1];
  if (prev === "/" || prev === "\\") return BONUS_PATH_BOUNDARY;
  if (prev === "-" || prev === "_" || prev === "." || /\s/.test(prev)) {
    return BONUS_WORD_BOUNDARY;
  }
  if (isLowerChar(prev) && isUpperChar(chars[idx])) {
    return BONUS_CAMEL_BOUNDARY;
  }
  return 0;
}

function quickSubsequenceCheck(lowerText: string[], lowerTerm: string[]): boolean {
  if (lowerTerm.length === 0) return true;
  if (lowerTerm.length > lowerText.length) return false;
  let ti = 0;
  for (let j = 0; j < lowerText.length; j += 1) {
    if (lowerText[j] === lowerTerm[ti]) {
      ti += 1;
      if (ti === lowerTerm.length) return true;
    }
  }
  return false;
}

function matchTermGreedy(
  chars: string[],
  lowerText: string[],
  lowerTerm: string[],
): FuzzyMatchResult | null {
  let score = 0;
  let prevIdx = -1;
  let ti = 0;
  const indices: number[] = [];
  for (let j = 0; j < lowerText.length; j += 1) {
    if (lowerText[j] !== lowerTerm[ti]) continue;
    let bonus = boundaryBonus(chars, j);
    if (prevIdx >= 0) {
      const gap = j - prevIdx - 1;
      if (gap === 0) {
        if (BONUS_CONSECUTIVE > bonus) bonus = BONUS_CONSECUTIVE;
      } else {
        score += PENALTY_GAP_START + (gap - 1) * PENALTY_GAP_EXTENSION;
      }
    }
    score += SCORE_MATCH + bonus;
    indices.push(j);
    prevIdx = j;
    ti += 1;
    if (ti === lowerTerm.length) {
      return { score, indices };
    }
  }
  return null;
}

function matchTermChars(
  chars: string[],
  lowerText: string[],
  lowerTerm: string[],
): FuzzyMatchResult | null {
  const m = lowerTerm.length;
  const n = lowerText.length;
  if (m === 0) return { score: 0, indices: [] };
  if (!quickSubsequenceCheck(lowerText, lowerTerm)) return null;
  if (m * n > MAX_DP_WORK) {
    return matchTermGreedy(chars, lowerText, lowerTerm);
  }

  const bonuses = new Int32Array(n);
  for (let j = 0; j < n; j += 1) {
    bonuses[j] = boundaryBonus(chars, j);
  }

  const NEG_INF = -1 << 28;
  const matchTable = new Int32Array(m * n);
  const backTable = new Int32Array(m * n);
  matchTable.fill(NEG_INF);
  backTable.fill(-1);

  const prevGapScore = new Int32Array(n);
  const prevGapIdx = new Int32Array(n);
  const currGapScore = new Int32Array(n);
  const currGapIdx = new Int32Array(n);

  // Row 0
  let rowBest = NEG_INF;
  for (let j = 0; j < n; j += 1) {
    if (lowerText[j] === lowerTerm[0]) {
      const score = SCORE_MATCH + bonuses[j];
      matchTable[j] = score;
      if (score > rowBest) rowBest = score;
    }
    if (j === 0) {
      if (matchTable[0] > NEG_INF) {
        prevGapScore[0] = matchTable[0] + PENALTY_GAP_START;
        prevGapIdx[0] = 0;
      } else {
        prevGapScore[0] = NEG_INF;
        prevGapIdx[0] = -1;
      }
    } else {
      let bestScore = NEG_INF;
      let bestIdx = -1;
      if (prevGapScore[j - 1] > NEG_INF) {
        bestScore = prevGapScore[j - 1] + PENALTY_GAP_EXTENSION;
        bestIdx = prevGapIdx[j - 1];
      }
      if (matchTable[j] > NEG_INF) {
        const withGap = matchTable[j] + PENALTY_GAP_START;
        if (withGap > bestScore) {
          bestScore = withGap;
          bestIdx = j;
        }
      }
      prevGapScore[j] = bestScore;
      prevGapIdx[j] = bestIdx;
    }
  }
  if (rowBest === NEG_INF) return null;

  // Rows 1..m-1
  for (let i = 1; i < m; i += 1) {
    const prevRowOffset = (i - 1) * n;
    const rowOffset = i * n;
    rowBest = NEG_INF;
    for (let j = 0; j < n; j += 1) {
      if (j >= i && lowerText[j] === lowerTerm[i]) {
        let best = NEG_INF;
        let prevChoice = -1;
        const prevConsec = matchTable[prevRowOffset + j - 1];
        if (prevConsec > NEG_INF) {
          const consecBonus = Math.max(BONUS_CONSECUTIVE, bonuses[j]);
          const cand = prevConsec + SCORE_MATCH + consecBonus;
          if (cand > best) {
            best = cand;
            prevChoice = j - 1;
          }
        }
        if (j >= 2 && prevGapScore[j - 2] > NEG_INF) {
          const cand = prevGapScore[j - 2] + SCORE_MATCH + bonuses[j];
          if (cand > best) {
            best = cand;
            prevChoice = prevGapIdx[j - 2];
          }
        }
        matchTable[rowOffset + j] = best;
        backTable[rowOffset + j] = prevChoice;
        if (best > rowBest) rowBest = best;
      }
      if (j === 0) {
        if (matchTable[rowOffset] > NEG_INF) {
          currGapScore[0] = matchTable[rowOffset] + PENALTY_GAP_START;
          currGapIdx[0] = 0;
        } else {
          currGapScore[0] = NEG_INF;
          currGapIdx[0] = -1;
        }
      } else {
        let bestScore = NEG_INF;
        let bestIdx = -1;
        if (currGapScore[j - 1] > NEG_INF) {
          bestScore = currGapScore[j - 1] + PENALTY_GAP_EXTENSION;
          bestIdx = currGapIdx[j - 1];
        }
        if (matchTable[rowOffset + j] > NEG_INF) {
          const withGap = matchTable[rowOffset + j] + PENALTY_GAP_START;
          if (withGap > bestScore) {
            bestScore = withGap;
            bestIdx = j;
          }
        }
        currGapScore[j] = bestScore;
        currGapIdx[j] = bestIdx;
      }
    }
    if (rowBest === NEG_INF) return null;
    prevGapScore.set(currGapScore);
    prevGapIdx.set(currGapIdx);
  }

  const lastRowOffset = (m - 1) * n;
  let bestEnd = -1;
  let bestScore = NEG_INF;
  for (let j = 0; j < n; j += 1) {
    const score = matchTable[lastRowOffset + j];
    if (score > bestScore) {
      bestScore = score;
      bestEnd = j;
    }
  }
  if (bestEnd < 0 || bestScore === NEG_INF) return null;

  const indices = new Array<number>(m);
  let col = bestEnd;
  for (let i = m - 1; i >= 0; i -= 1) {
    indices[i] = col;
    col = backTable[i * n + col];
  }
  return { score: bestScore, indices };
}

/**
 * fzf-style fuzzy matcher: case-insensitive, space-separated AND terms,
 * subsequence matching (e.g. "ab" matches "acb" and "ActionBar.tsx") with
 * boundary, consecutive, and basename preference scoring.
 */
export function fuzzyMatch(text: string, query: string): FuzzyMatchResult | null {
  const trimmed = String(query || "").trim();
  if (!trimmed) {
    return { score: 0, indices: [] };
  }
  const terms = trimmed.split(/\s+/).filter(Boolean);
  if (terms.length === 0) {
    return { score: 0, indices: [] };
  }

  const chars: string[] = [];
  const codeUnitOffsets: number[] = [];
  for (let offset = 0; offset < text.length; ) {
    const cp = text.codePointAt(offset)!;
    const ch = String.fromCodePoint(cp);
    chars.push(ch);
    codeUnitOffsets.push(offset);
    offset += ch.length;
  }
  const lowerText = chars.map((ch) => ch.toLowerCase());

  let baseStart = 0;
  for (let i = chars.length - 1; i >= 0; i -= 1) {
    if (chars[i] === "/" || chars[i] === "\\") {
      baseStart = i + 1;
      break;
    }
  }

  let totalScore = 0;
  const matchedSet = new Set<number>();

  for (const rawTerm of terms) {
    const lowerTerm = Array.from(rawTerm.toLowerCase());
    let best = matchTermChars(chars, lowerText, lowerTerm);
    if (!best) return null;

    if (baseStart === 0) {
      best = {
        score: best.score + BONUS_BASENAME_MATCH,
        indices: best.indices,
      };
    } else if (baseStart < chars.length) {
      const baseResult = matchTermChars(
        chars.slice(baseStart),
        lowerText.slice(baseStart),
        lowerTerm,
      );
      if (baseResult && baseResult.score + BONUS_BASENAME_MATCH > best.score) {
        best = {
          score: baseResult.score + BONUS_BASENAME_MATCH,
          indices: baseResult.indices.map((idx) => idx + baseStart),
        };
      }
    }

    totalScore += best.score;
    for (const charIdx of best.indices) {
      const start = codeUnitOffsets[charIdx];
      const len = chars[charIdx].length;
      for (let k = 0; k < len; k += 1) {
        matchedSet.add(start + k);
      }
    }
  }

  const indices = Array.from(matchedSet).sort((a, b) => a - b);
  return { score: totalScore, indices };
}

export function splitFuzzyHighlightSegments(
  text: string,
  indices: number[],
): Array<{ text: string; matched: boolean }> {
  if (!text || indices.length === 0) {
    return text ? [{ text, matched: false }] : [];
  }
  const matchedSet = new Set(indices);
  const segments: Array<{ text: string; matched: boolean }> = [];
  let currentText = "";
  let currentMatched = matchedSet.has(0);
  for (let i = 0; i < text.length; i += 1) {
    const isMatched = matchedSet.has(i);
    if (isMatched !== currentMatched && currentText) {
      segments.push({ text: currentText, matched: currentMatched });
      currentText = "";
      currentMatched = isMatched;
    }
    currentText += text[i];
  }
  if (currentText) {
    segments.push({ text: currentText, matched: currentMatched });
  }
  return segments;
}
