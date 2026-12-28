import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";
import { findBrowserExecutable, getFreePort } from "./browserExecutable.mjs";

let server;
let browser;

before(async () => {
  const executablePath = await findBrowserExecutable();
  assert.ok(executablePath, "Requires an installed Chromium browser");
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { host: "127.0.0.1", port: await getFreePort() },
    logLevel: "error",
  });
  await server.listen();
  browser = await chromium.launch({
    executablePath,
    headless: true,
    ...(process.platform === "linux" ? { args: ["--no-sandbox"] } : {}),
  });
});

after(async () => {
  await browser?.close();
  await server?.close();
});

async function openFixture() {
  const page = await browser.newPage({
    viewport: { width: 520, height: 720 },
    locale: "zh-CN",
  });
  page.setDefaultTimeout(10000);
  const pageErrors = [];
  page.on("pageerror", (error) => pageErrors.push(error.message));

  await page.route("**/api/agents/memory*", (route) =>
    route.fulfill({ json: { total_memory_bytes: 0, agents: [] } }),
  );
  await page.route("**/api/agents*", (route) =>
    route.fulfill({
      json: {
        agents: [
          {
            name: "claude",
            available: true,
            last_used: true,
            default_model_id: "claude-sonnet-4-5",
            models: [{ id: "claude-sonnet-4-5", name: "Claude Sonnet 4.5" }],
          },
        ],
      },
    }),
  );
  await page.route("**/api/shells*", (route) => route.fulfill({ json: { shells: [] } }));

  const { port } = server.httpServer.address();
  await page.goto(`http://127.0.0.1:${port}/tests/composer-navigation.html`);
  await page.waitForSelector(".token-editor-input");
  await page.locator(".token-editor-input").focus();

  const getEditorState = () =>
    page.evaluate(() => {
      const root = document.querySelector(".token-editor-input");
      const sel = window.getSelection();
      const text = (root.innerText || "").replace(/\r\n/g, "\n").replace(/\n$/, "");
      // Compute logical character offset inside root (counting text chars and BR as 1).
      const nodeLen = (node) => {
        if (node.nodeType === Node.TEXT_NODE) return node.nodeValue?.length ?? 0;
        if (node.nodeType === Node.ELEMENT_NODE) {
          if (node.tagName === "BR") return 1;
          let sum = 0;
          for (let c = node.firstChild; c; c = c.nextSibling) sum += nodeLen(c);
          return sum;
        }
        return 0;
      };
      const caretOffset = (() => {
        if (!sel || sel.rangeCount === 0 || !root.contains(sel.anchorNode)) return -1;
        let off = 0;
        let found = false;
        const visit = (node) => {
          if (found) return;
          if (node === sel.anchorNode) {
            if (node.nodeType === Node.TEXT_NODE) {
              off += sel.anchorOffset;
            } else {
              for (let i = 0; i < sel.anchorOffset; i += 1) off += nodeLen(node.childNodes[i]);
            }
            found = true;
            return;
          }
          if (node.nodeType === Node.TEXT_NODE) {
            off += node.nodeValue?.length ?? 0;
            return;
          }
          if (node.nodeType === Node.ELEMENT_NODE) {
            if (node.tagName === "BR") {
              off += 1;
              return;
            }
            for (let c = node.firstChild; c; c = c.nextSibling) visit(c);
          }
        };
        visit(root);
        return found ? off : -1;
      })();
      return {
        text,
        caretOffset,
        anchorNodeName: sel?.anchorNode?.nodeName ?? null,
        anchorText: sel?.anchorNode?.nodeValue ?? null,
        anchorOffset: sel?.anchorOffset ?? -1,
      };
    });

  const typeLines = async (lines) => {
    for (let i = 0; i < lines.length; i += 1) {
      if (lines[i]) {
        await page.keyboard.insertText(lines[i]);
      }
      if (i < lines.length - 1) {
        await page.keyboard.press("Shift+Enter");
      }
    }
    await page.waitForTimeout(30);
  };

  return { page, pageErrors, getEditorState, typeLines };
}

test("End jumps to line end first, and jumps to input box end when already at line end", async () => {
  const { page, pageErrors, getEditorState, typeLines } = await openFixture();
  try {
    // 1. Hard multi-line text: "alpha\nbeta\ngamma"
    await typeLines(["alpha", "beta", "gamma"]);
    // Place caret at "al|pha"
    await page.evaluate(() => {
      const root = document.querySelector(".token-editor-input");
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      const firstText = walker.nextNode();
      window.getSelection().collapse(firstText, 2);
    });
    await page.waitForTimeout(30);

    // First End: jumps to end of line 1 ("alpha|")
    await page.keyboard.press("End");
    await page.waitForTimeout(30);
    let st = await getEditorState();
    assert.equal(st.anchorText, "alpha");
    assert.equal(st.anchorOffset, 5);
    assert.equal(st.caretOffset, 5);

    // Second End (already at end of line 1): jumps to end of entire box ("gamma|")
    await page.keyboard.press("End");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.anchorText, "gamma");
    assert.equal(st.anchorOffset, 5);
    assert.equal(st.caretOffset, "alpha\nbeta\ngamma".length);

    // 2. Empty middle line: "alpha\n\ngamma"
    await page.keyboard.press("Control+a");
    await page.keyboard.press("Backspace");
    await page.waitForTimeout(30);
    await typeLines(["alpha", "", "gamma"]);
    // Move up from "gamma" onto the empty middle line
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.text, "alpha\n\ngamma");
    assert.equal(st.caretOffset, 6); // right after first <br>

    // On an empty line, caret is already at line end -> End jumps directly to box end
    await page.keyboard.press("End");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.anchorText, "gamma");
    assert.equal(st.anchorOffset, 5);

    // 3. Soft-wrapped long line (no explicit newlines, wraps into 3+ visual lines)
    await page.keyboard.press("Control+a");
    await page.keyboard.press("Backspace");
    await page.waitForTimeout(30);
    const wrappedText =
      "word01 word02 word03 word04 word05 word06 word07 word08 word09 word10 word11 word12 word13 word14 word15 word16";
    await page.keyboard.insertText(wrappedText);
    await page.waitForTimeout(30);

    // Verify it actually wrapped across at least 3 visual lines
    const visualLineCount = await page.evaluate(() => {
      const root = document.querySelector(".token-editor-input");
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      const t = walker.nextNode();
      const r = document.createRange();
      r.selectNodeContents(t);
      const tops = [];
      for (const rect of Array.from(r.getClientRects())) {
        const mid = (rect.top + rect.bottom) / 2;
        if (!tops.some((v) => Math.abs(v - mid) < 6)) tops.push(mid);
      }
      return tops.length;
    });
    assert.ok(visualLineCount >= 3, `Expected >= 3 visual lines, got ${visualLineCount}`);

    // Place caret at offset 2 (visual line 1)
    await page.evaluate(() => {
      const root = document.querySelector(".token-editor-input");
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      window.getSelection().collapse(walker.nextNode(), 2);
    });
    await page.waitForTimeout(30);

    // First End: jumps to end of visual line 1 (strictly before end of box)
    await page.keyboard.press("End");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.ok(st.caretOffset > 2 && st.caretOffset < wrappedText.length, `Expected line 1 end, got ${st.caretOffset}`);
    const line1EndOffset = st.caretOffset;

    // Second End: already at end of visual line 1 -> jumps to end of box
    await page.keyboard.press("End");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.caretOffset, wrappedText.length);

    // Move to line 2 start (downstream at line1EndOffset) -> End jumps to line 2 end, NOT box end
    await page.evaluate((offset) => {
      const root = document.querySelector(".token-editor-input");
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      window.getSelection().collapse(walker.nextNode(), offset);
    }, line1EndOffset);
    await page.waitForTimeout(30);
    await page.keyboard.press("End");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.ok(
      st.caretOffset > line1EndOffset && st.caretOffset < wrappedText.length,
      `Expected line 2 end between ${line1EndOffset} and ${wrappedText.length}, got ${st.caretOffset}`,
    );

    assert.deepEqual(pageErrors, []);
  } finally {
    await page.close();
  }
});

test("Home jumps to line start first, and jumps to input box start when already at line start", async () => {
  const { page, pageErrors, getEditorState, typeLines } = await openFixture();
  try {
    // 1. Hard multi-line text: "alpha\nbeta\ngamma"
    await typeLines(["alpha", "beta", "gamma"]);
    // Place caret at "gam|ma"
    await page.evaluate(() => {
      const root = document.querySelector(".token-editor-input");
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      let lastText = null;
      for (let n = walker.nextNode(); n; n = walker.nextNode()) lastText = n;
      window.getSelection().collapse(lastText, 3);
    });
    await page.waitForTimeout(30);

    // First Home: jumps to start of line 3 ("|gamma")
    await page.keyboard.press("Home");
    await page.waitForTimeout(30);
    let st = await getEditorState();
    assert.equal(st.anchorText, "gamma");
    assert.equal(st.anchorOffset, 0);
    assert.equal(st.caretOffset, "alpha\nbeta\n".length);

    // Second Home (already at start of line 3): jumps to start of entire box ("|alpha")
    await page.keyboard.press("Home");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.anchorText, "alpha");
    assert.equal(st.anchorOffset, 0);
    assert.equal(st.caretOffset, 0);

    // 2. Empty middle line: "alpha\n\ngamma"
    await page.keyboard.press("Control+a");
    await page.keyboard.press("Backspace");
    await page.waitForTimeout(30);
    await typeLines(["alpha", "", "gamma"]);
    // Move up from "gamma" onto the empty middle line
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.caretOffset, 6);

    // On an empty line, caret is already at line start -> Home jumps directly to box start
    await page.keyboard.press("Home");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.anchorText, "alpha");
    assert.equal(st.anchorOffset, 0);
    assert.equal(st.caretOffset, 0);

    // 3. Soft-wrapped long line (3+ visual lines)
    await page.keyboard.press("Control+a");
    await page.keyboard.press("Backspace");
    await page.waitForTimeout(30);
    const wrappedText =
      "word01 word02 word03 word04 word05 word06 word07 word08 word09 word10 word11 word12 word13 word14 word15 word16";
    await page.keyboard.insertText(wrappedText);
    await page.waitForTimeout(30);

    // Caret is at end of last visual line. First Home jumps to start of last visual line (not 0).
    await page.keyboard.press("Home");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.ok(
      st.caretOffset > 0 && st.caretOffset < wrappedText.length,
      `Expected last line start between 0 and ${wrappedText.length}, got ${st.caretOffset}`,
    );
    const lastLineStartOffset = st.caretOffset;

    // Second Home (already at start of last visual line): jumps to start of box (0)
    await page.keyboard.press("Home");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.caretOffset, 0);

    // Move to visual line 1 end (upstream at line 1 wrap boundary) -> Home jumps to 0 (line 1 start)
    await page.keyboard.press("End");
    await page.waitForTimeout(30);
    const line1EndOffset = (await getEditorState()).caretOffset;
    assert.ok(line1EndOffset > 0 && line1EndOffset < lastLineStartOffset);
    await page.keyboard.press("Home");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.caretOffset, 0);

    // Move to end of visual line 2 (upstream at lastLineStartOffset) -> Home jumps to start of line 2 (not 0, not stuck)
    await page.evaluate((offset) => {
      const root = document.querySelector(".token-editor-input");
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      window.getSelection().collapse(walker.nextNode(), offset + 2);
    }, line1EndOffset);
    await page.waitForTimeout(30);
    await page.keyboard.press("End");
    await page.waitForTimeout(30);
    assert.equal((await getEditorState()).caretOffset, lastLineStartOffset);
    await page.keyboard.press("Home");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.caretOffset, line1EndOffset);

    assert.deepEqual(pageErrors, []);
  } finally {
    await page.close();
  }
});

test("ArrowUp/ArrowDown move multi-line cursor first and only trigger input history at first/last line", async () => {
  const { page, pageErrors, getEditorState, typeLines } = await openFixture();
  try {
    // 1. Multi-line draft with hard newlines
    await typeLines(["draft 1", "draft 2", "draft 3"]);
    let st = await getEditorState();
    assert.equal(st.text, "draft 1\ndraft 2\ndraft 3");
    assert.equal(st.anchorText, "draft 3");

    // ArrowUp on line 3 -> moves to line 2 (does NOT trigger history)
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.text, "draft 1\ndraft 2\ndraft 3");
    assert.equal(st.anchorText, "draft 2");

    // ArrowUp on line 2 -> moves to line 1 (does NOT trigger history)
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.text, "draft 1\ndraft 2\ndraft 3");
    assert.equal(st.anchorText, "draft 1");

    // ArrowUp on line 1 -> triggers previous history ("hist line 1\nhist line 2\nhist line 3")
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(50);
    st = await getEditorState();
    assert.equal(st.text, "hist line 1\nhist line 2\nhist line 3");
    assert.equal(st.anchorText, "hist line 3");

    // Inside multi-line history entry: ArrowUp moves up lines without losing history state
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.text, "hist line 1\nhist line 2\nhist line 3");
    assert.equal(st.anchorText, "hist line 2");

    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.text, "hist line 1\nhist line 2\nhist line 3");
    assert.equal(st.anchorText, "hist line 1");

    // ArrowUp on line 1 of history -> navigates to older single-line entry
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(50);
    st = await getEditorState();
    assert.equal(st.text, "older single");

    // ArrowDown on single-line history -> navigates forward to multi-line history entry
    await page.keyboard.press("ArrowDown");
    await page.waitForTimeout(50);
    st = await getEditorState();
    assert.equal(st.text, "hist line 1\nhist line 2\nhist line 3");

    // Move up to line 1, then ArrowDown moves through lines 2 and 3 before restoring draft
    await page.keyboard.press("ArrowUp");
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(30);
    assert.equal((await getEditorState()).anchorText, "hist line 1");

    await page.keyboard.press("ArrowDown");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.text, "hist line 1\nhist line 2\nhist line 3");
    assert.equal(st.anchorText, "hist line 2");

    await page.keyboard.press("ArrowDown");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.text, "hist line 1\nhist line 2\nhist line 3");
    assert.equal(st.anchorText, "hist line 3");

    // ArrowDown on last line -> restores saved draft!
    await page.keyboard.press("ArrowDown");
    await page.waitForTimeout(50);
    st = await getEditorState();
    assert.equal(st.text, "draft 1\ndraft 2\ndraft 3");

    // 2. Soft-wrapped visual lines: ArrowUp moves across wrapped lines before history
    await page.keyboard.press("Control+a");
    await page.keyboard.press("Backspace");
    await page.waitForTimeout(30);
    const wrappedText =
      "alpha01 alpha02 alpha03 alpha04 alpha05 alpha06 alpha07 alpha08 alpha09 alpha10 alpha11 alpha12 alpha13 alpha14 alpha15 alpha16";
    await page.keyboard.insertText(wrappedText);
    await page.waitForTimeout(30);

    // Caret is at end (last visual line). ArrowUp must move up, not load history!
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(30);
    st = await getEditorState();
    assert.equal(st.text, wrappedText);
    assert.ok(st.caretOffset < wrappedText.length, `Expected caret to move up from ${wrappedText.length}, got ${st.caretOffset}`);

    // Keep pressing ArrowUp until we reach line 1, then one more ArrowUp loads history
    let steps = 0;
    while ((await getEditorState()).text === wrappedText && steps < 6) {
      await page.keyboard.press("ArrowUp");
      await page.waitForTimeout(40);
      steps += 1;
    }
    st = await getEditorState();
    assert.equal(st.text, "hist line 1\nhist line 2\nhist line 3");
    assert.ok(steps >= 2, `Expected multiple ArrowUp presses across wrapped lines before history, got ${steps}`);

    // 3. Soft-wrap boundary affinity:
    // End of line 1 (upstream at wrap offset) -> ArrowUp triggers history;
    // Start of line 2 (downstream at same wrap offset) -> ArrowUp moves to line 1 instead.
    await page.keyboard.press("ArrowDown");
    await page.waitForTimeout(50);
    assert.equal((await getEditorState()).text, wrappedText);

    // Move to visual line 1 offset 2, then press End -> upstream at line 1 end
    await page.evaluate(() => {
      const root = document.querySelector(".token-editor-input");
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      window.getSelection().collapse(walker.nextNode(), 2);
    });
    await page.waitForTimeout(30);
    await page.keyboard.press("End");
    await page.waitForTimeout(30);
    const wrapBoundaryOffset = (await getEditorState()).caretOffset;
    assert.ok(wrapBoundaryOffset > 2 && wrapBoundaryOffset < wrappedText.length);

    // At line 1 end (upstream), ArrowUp should trigger history!
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(50);
    assert.equal((await getEditorState()).text, "hist line 1\nhist line 2\nhist line 3");

    // Restore draft and place caret at start of line 2 (downstream at exact same wrapBoundaryOffset)
    await page.keyboard.press("ArrowDown");
    await page.waitForTimeout(50);
    assert.equal((await getEditorState()).text, wrappedText);
    await page.evaluate((offset) => {
      const root = document.querySelector(".token-editor-input");
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      window.getSelection().collapse(walker.nextNode(), offset);
    }, wrapBoundaryOffset);
    await page.waitForTimeout(30);

    // At line 2 start (downstream), ArrowUp must move to line 1, NOT trigger history!
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(40);
    st = await getEditorState();
    assert.equal(st.text, wrappedText);
    assert.ok(st.caretOffset < wrapBoundaryOffset, `Expected caret to move onto line 1 (< ${wrapBoundaryOffset}), got ${st.caretOffset}`);

    assert.deepEqual(pageErrors, []);
  } finally {
    await page.close();
  }
});
