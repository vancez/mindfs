import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

const gitStatusPanel = readFileSync(
  new URL("../src/components/GitStatusPanel.tsx", import.meta.url),
  "utf8",
);
const app = readFileSync(
  new URL("../src/App.tsx", import.meta.url),
  "utf8",
);

assert.match(
  gitStatusPanel,
  /selectedPath\?:\s*string;/,
  "GitStatusPanel should accept a controlled selectedPath prop",
);
assert.match(
  gitStatusPanel,
  /useEffect\(\(\) => \{\s*if \(isSelectionControlled && !selectedPath\) \{\s*setHoveredActionPath\(""\);\s*setSelectedActionPath\(""\);\s*\}\s*\}, \[isSelectionControlled, selectedPath\]\);/,
  "clearing selectedPath when leaving a diff page should also clear hover and local action selection",
);
assert.match(
  gitStatusPanel,
  /const isSelected = isSelectionControlled\s*\?\s*item\.is_dir === true\s*\?\s*selectedActionPath === actionKey\s*:\s*selectedPath === item\.path\s*:\s*selectedActionPath === actionKey;/,
  "file row action visibility should follow the controlled selectedPath when provided",
);

assert.match(
  app,
  /const activeWorktreeGitDiff =\s*!selectedSession &&\s*!activePendingPluginTrust &&\s*gitDiff &&\s*gitDiff\.source !== "commit" &&\s*gitDiff\.source !== "commit_range" &&\s*!gitDiff\.commit &&\s*!gitDiff\.svn_status &&\s*activeGitDiffOrigin/,
  "activeWorktreeGitDiff should automatically clear when switching to session, kanban, file, commit diff, SVN diff, or plugin trust views",
);
assert.match(
  app,
  /<GitStatusPanel[\s\S]*?selectedPath=\{[\s\S]*?activeWorktreeGitDiff &&[\s\S]*?activeWorktreeGitDiff\.rootId === root &&[\s\S]*?!activeWorktreeGitDiff\.repoPath[\s\S]*?\? activeWorktreeGitDiff\.path[\s\S]*?: ""[\s\S]*?\}/,
  "root git status panel should bind selectedPath to activeWorktreeGitDiff",
);
assert.match(
  app,
  /<GitStatusPanel[\s\S]*?selectedPath=\{[\s\S]*?activeWorktreeGitDiff &&[\s\S]*?activeWorktreeGitDiff\.rootId === \(targetRootId \|\| root\) &&[\s\S]*?activeWorktreeGitDiff\.repoPath ===[\s\S]*?\? activeWorktreeGitDiff\.path[\s\S]*?: ""[\s\S]*?\}/,
  "worktree git status panel should bind selectedPath to activeWorktreeGitDiff",
);
