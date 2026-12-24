import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { chromium } from "playwright-core";
import { createServer } from "vite";
import { findBrowserExecutable, getFreePort } from "./browserExecutable.mjs";


const fixtureRoot = fileURLToPath(new URL("./lexical-ime", import.meta.url));

let server;
let browser;
let browserPath;

before(async () => {
  browserPath = await findBrowserExecutable();
  assert.ok(browserPath, "This E2E requires an installed Chromium browser");
  server = await createServer({
    configFile: false,
    root: fixtureRoot,
    server: { host: "127.0.0.1", port: await getFreePort() },
  });
  await server.listen();
  browser = await chromium.launch({
    executablePath: browserPath,
    headless: true,
    ...(process.platform === "linux" ? { args: ["--no-sandbox"] } : {}),
  });
});

after(async () => {
  await browser?.close();
  await server?.close();
});

async function openProbe() {
  const page = await browser.newPage();
  const pageErrors = [];
  page.on("pageerror", (error) => pageErrors.push(error.message));
  await page.goto(server.resolvedUrls.local[0]);
  await page.locator(".token-editor-input").focus();
  const cdp = await page.context().newCDPSession(page);
  const state = () => page.evaluate(() => window.__lexicalImeProbe);
  return { page, cdp, state, pageErrors };
}

async function commitRawImeText(cdp, text) {
  // 讯飞先结束空组合、再 insertText 提交英文；旧版 Lexical 会延迟删除已重新写入的空框节点。
  // 此处复现真实事件顺序，验证 Lexical 在回收空节点前重新检查节点内容（上游 #8701）。
  await cdp.send("Input.imeSetComposition", {
    text,
    selectionStart: text.length,
    selectionEnd: text.length,
  });
  await cdp.send("Input.dispatchKeyEvent", {
    type: "keyDown",
    key: "Enter",
    code: "Enter",
    windowsVirtualKeyCode: 13,
  });
  await cdp.send("Input.imeSetComposition", { text: "", selectionStart: 0, selectionEnd: 0 });
  await cdp.send("Input.insertText", { text });
}

test("空框的讯飞式空 compositionend 后提交英文不会丢失或发送", async () => {
  const { page, cdp, state, pageErrors } = await openProbe();
  try {
    await commitRawImeText(cdp, "hello");
    await page.waitForTimeout(80); // 覆盖 Lexical 延迟 20ms 的空节点回收。
    let result = await state();
    assert.deepEqual(pageErrors, []);
    assert.ok(result.events.includes("compositionend:::"), JSON.stringify(result.events));
    assert.ok(
      result.events.includes("beforeinput:hello:insertText:false"),
      JSON.stringify(result.events),
    );
    assert.equal(result.text, "hello", JSON.stringify(result.events));
    assert.equal(result.submitCount, 0);
    await page.waitForTimeout(200); // 越过 120ms 的 IME Enter 守卫窗口。
    await page.keyboard.press("Enter");
    result = await state();
    assert.equal(result.submitCount, 1);
    assert.equal(result.text, "hello");
  } finally {
    await page.close();
  }
});

test("已有正文的组合提交不重复，真正取消组合仍保持空框", async () => {
  const first = await openProbe();
  try {
    await first.cdp.send("Input.insertText", { text: "prefix" });
    await commitRawImeText(first.cdp, "hello");
    await first.page.waitForTimeout(80);
    assert.equal((await first.state()).text, "prefixhello");
    assert.equal((await first.state()).submitCount, 0);
    assert.deepEqual(first.pageErrors, []);
  } finally {
    await first.page.close();
  }

  const cancelled = await openProbe();
  try {
    await cancelled.cdp.send("Input.imeSetComposition", {
      text: "ni",
      selectionStart: 2,
      selectionEnd: 2,
    });
    await cancelled.cdp.send("Input.imeSetComposition", {
      text: "",
      selectionStart: 0,
      selectionEnd: 0,
    });
    await cancelled.page.waitForTimeout(80);
    assert.equal((await cancelled.state()).text, "");
    assert.equal((await cancelled.state()).submitCount, 0);
    assert.deepEqual(cancelled.pageErrors, []);
  } finally {
    await cancelled.page.close();
  }
});

// iOS 键盘听写改写已插入文本时，会在 beforeinput 上带一个 targetRange 指明要替换的文本，
// 同时组合过程可能留下一个非折叠的旧选区。Lexical 只在选区折叠时才采纳 targetRange，
// 结果改写落到旧选区上、把别的字删掉（facebook/lexical#6940）。这里按 WebKit 的事件形状
// 构造 beforeinput：insertText + data + targetRange（听写改写/关机提交），以及
// insertReplacementText + dataTransfer + targetRange（纠错替换）。
async function sendDictationRevision(page, { inputType, text, target, staleSelection }) {
  const result = await page.evaluate((options) => {
    const root = document.querySelector(".token-editor-input");
    const findTextRange = (needle) => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      const nodes = [];
      let content = "";
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        nodes.push({ node, start: content.length });
        content += node.nodeValue;
      }
      const start = content.indexOf(needle);
      if (start < 0) return null;
      const end = start + needle.length;
      const first = nodes.find(({ node, start: nodeStart }) => start < nodeStart + node.nodeValue.length);
      const last = nodes.find(({ node, start: nodeStart }) => end <= nodeStart + node.nodeValue.length);
      return {
        startContainer: first.node,
        startOffset: start - first.start,
        endContainer: last.node,
        endOffset: end - last.start,
      };
    };

    const stale = findTextRange(options.staleSelection);
    const target = findTextRange(options.target);
    if (!stale || !target) {
      return { error: `text not found: ${options.staleSelection} / ${options.target}` };
    }
    const staleRange = document.createRange();
    staleRange.setStart(stale.startContainer, stale.startOffset);
    staleRange.setEnd(stale.endContainer, stale.endOffset);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(staleRange);

    const targetRange = new StaticRange(target);
    const event = new InputEvent("beforeinput", {
      bubbles: true,
      cancelable: true,
      inputType: options.inputType,
      data: options.inputType === "insertText" ? options.text : null,
    });
    Object.defineProperty(event, "getTargetRanges", { value: () => [targetRange] });
    if (options.inputType === "insertReplacementText") {
      const dataTransfer = new DataTransfer();
      dataTransfer.setData("text/plain", options.text);
      Object.defineProperty(event, "dataTransfer", { value: dataTransfer });
    }
    root.dispatchEvent(event);
    return {};
  }, { inputType, text, target, staleSelection });
  assert.equal(result.error, undefined, result.error);
}

test("iOS 听写改写按 targetRange 替换目标词而不是旧选区", async () => {
  const { page, cdp, state, pageErrors } = await openProbe();
  try {
    await cdp.send("Input.insertText", { text: "不同的agent是不是通用的?" });
    await sendDictationRevision(page, {
      inputType: "insertText",
      text: "A",
      target: "agent",
      staleSelection: "是不是",
    });
    await page.waitForTimeout(80);
    assert.deepEqual(pageErrors, []);
    assert.equal((await state()).text, "不同的A是不是通用的?");
  } finally {
    await page.close();
  }
});

test("iOS 听写结束提交按 targetRange 删除应改写的片段而不是旧选区", async () => {
  const { page, cdp, state, pageErrors } = await openProbe();
  try {
    await cdp.send("Input.insertText", { text: "不同的A是不是通用的?" });
    await sendDictationRevision(page, {
      inputType: "insertText",
      text: "",
      target: "A是不是",
      staleSelection: "是不是",
    });
    await page.waitForTimeout(80);
    assert.deepEqual(pageErrors, []);
    assert.equal((await state()).text, "不同的通用的?");
  } finally {
    await page.close();
  }
});

test("insertReplacementText 纠错替换由 Lexical 按 targetRange 处理而不是当粘贴插入", async () => {
  const { page, cdp, state, pageErrors } = await openProbe();
  try {
    await cdp.send("Input.insertText", { text: "this is a test" });
    await sendDictationRevision(page, {
      inputType: "insertReplacementText",
      text: "best",
      target: "test",
      staleSelection: "this",
    });
    await page.waitForTimeout(80);
    assert.deepEqual(pageErrors, []);
    assert.equal((await state()).text, "this is a best");
  } finally {
    await page.close();
  }
});

test("正常打字覆盖选区仍然替换选中的文本", async () => {
  const { page, cdp, state, pageErrors } = await openProbe();
  try {
    await cdp.send("Input.insertText", { text: "this is a test" });
    await page.evaluate(() => {
      const root = document.querySelector(".token-editor-input");
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      const nodes = [];
      let content = "";
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        nodes.push({ node, start: content.length });
        content += node.nodeValue;
      }
      const start = content.indexOf("test");
      const end = start + "test".length;
      const first = nodes.find(({ node, start: nodeStart }) => start < nodeStart + node.nodeValue.length);
      const last = nodes.find(({ node, start: nodeStart }) => end <= nodeStart + node.nodeValue.length);
      const range = document.createRange();
      range.setStart(first.node, start - first.start);
      range.setEnd(last.node, end - last.start);
      const selection = window.getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
    });
    await page.waitForTimeout(20);
    await page.keyboard.type("x");
    await page.waitForTimeout(80);
    assert.deepEqual(pageErrors, []);
    assert.equal((await state()).text, "this is a x");
  } finally {
    await page.close();
  }
});

// iOS 26 WebKit 把键盘听写当作组合会话来驱动：replaceDictatedText 先对上一段听写文本
// 发 beforeinput deleteContent（并同步 setComposition），后续改写用 insertCompositionText，
// 结束提交走 deleteCompositionText + insertFromComposition + compositionend。Chromium 的
// InputEvent 构造函数会把未知 inputType 归一成 ""，这里用 defineProperty 还原真实事件。
async function openIOSProbe() {
  const page = await browser.newPage({
    userAgent: "Mozilla/5.0 (iPhone; CPU iPhone OS 26_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Mobile/15E148 Safari/604.1",
  });
  await page.addInitScript(() => {
    Object.defineProperty(Navigator.prototype, "platform", { get: () => "iPhone" });
  });
  const pageErrors = [];
  page.on("pageerror", (error) => pageErrors.push(error.message));
  await page.goto(server.resolvedUrls.local[0]);
  await page.locator(".token-editor-input").focus();
  const cdp = await page.context().newCDPSession(page);
  const state = () => page.evaluate(() => window.__lexicalImeProbe);
  await page.evaluate(() => {
    const root = () => document.querySelector(".token-editor-input");
    const textNode = () => {
      const walker = document.createTreeWalker(root(), NodeFilter.SHOW_TEXT);
      return walker.nextNode();
    };
    const makeInputEvent = (type, { inputType, data = null, isComposing = false, cancelable = true, targetRange = null }) => {
      const event = new InputEvent(type, { bubbles: true, cancelable, data });
      Object.defineProperty(event, "inputType", { value: inputType });
      if (isComposing) {
        Object.defineProperty(event, "isComposing", { value: true });
      }
      if (targetRange) {
        Object.defineProperty(event, "getTargetRanges", { value: () => [targetRange] });
      }
      return event;
    };
    const staticRange = (node, start, end) => new StaticRange({
      startContainer: node,
      startOffset: start,
      endContainer: node,
      endOffset: end,
    });
    const selectDom = (node, start, end) => {
      const selection = window.getSelection();
      const range = document.createRange();
      range.setStart(node, start);
      range.setEnd(node, end);
      selection.removeAllRanges();
      selection.addRange(range);
    };
    window.__dictation = { root, textNode, makeInputEvent, staticRange, selectDom };
  });
  return { page, cdp, state, pageErrors };
}

test("iOS 26 听写组合会话：改写与确认提交不吞字", async () => {
  const { page, cdp, state, pageErrors } = await openIOSProbe();
  try {
    await cdp.send("Input.insertText", { text: "不同的agent是不是通用的?" });
    // 第一次 replaceDictatedText：选中旧听写文本 → deleteContent → setComposition("不同的A是不是通用的?")
    const firstTask = await page.evaluate(() => {
      const { root, textNode, makeInputEvent, staticRange, selectDom } = window.__dictation;
      const node = textNode();
      selectDom(node, 0, 15);
      const deleteEvent = makeInputEvent("beforeinput", {
        inputType: "deleteContent",
        targetRange: staticRange(node, 0, 15),
      });
      root().dispatchEvent(deleteEvent);
      const deletePrevented = deleteEvent.defaultPrevented;
      if (!deletePrevented) {
        node.data = "";
        selectDom(node, 0, 0);
        root().dispatchEvent(makeInputEvent("input", { inputType: "deleteContent" }));
      }
      root().dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "不同的agent是不是通用的?" }));
      const next = "不同的A是不是通用的?";
      root().dispatchEvent(new CompositionEvent("compositionupdate", { bubbles: true, data: next }));
      root().dispatchEvent(makeInputEvent("beforeinput", {
        inputType: "insertCompositionText",
        data: next,
        isComposing: true,
        cancelable: false,
        targetRange: staticRange(node, 0, 0),
      }));
      node.data = next;
      selectDom(node, next.length, next.length);
      root().dispatchEvent(makeInputEvent("input", { inputType: "insertCompositionText", data: next, isComposing: true }));
      return { deletePrevented };
    });
    assert.equal(firstTask.deletePrevented, false);
    await page.waitForTimeout(60);
    assert.equal((await state()).text, "不同的A是不是通用的?");

    // 组合进行中的改写：setComposition("不同的通用的?") 替换整段组合
    await page.evaluate(() => {
      const { root, textNode, makeInputEvent, staticRange, selectDom } = window.__dictation;
      const node = textNode();
      selectDom(node, 0, 11);
      const next = "不同的通用的?";
      root().dispatchEvent(new CompositionEvent("compositionupdate", { bubbles: true, data: next }));
      root().dispatchEvent(makeInputEvent("beforeinput", {
        inputType: "insertCompositionText",
        data: next,
        isComposing: true,
        cancelable: false,
        targetRange: staticRange(node, 0, 11),
      }));
      node.data = next;
      selectDom(node, next.length, next.length);
      root().dispatchEvent(makeInputEvent("input", { inputType: "insertCompositionText", data: next, isComposing: true }));
    });
    await page.waitForTimeout(60);
    assert.equal((await state()).text, "不同的通用的?");

    // 确认提交：deleteCompositionText → insertFromComposition(finalText) → compositionend 同步发生
    await page.evaluate(() => {
      const { root, textNode, makeInputEvent, staticRange, selectDom } = window.__dictation;
      const node = textNode();
      selectDom(node, 0, 7);
      root().dispatchEvent(makeInputEvent("beforeinput", {
        inputType: "deleteCompositionText",
        isComposing: true,
        cancelable: false,
        targetRange: staticRange(node, 0, 7),
      }));
      node.data = "";
      selectDom(node, 0, 0);
      root().dispatchEvent(makeInputEvent("input", { inputType: "deleteCompositionText", isComposing: true }));
      const finalText = "不同的agent是不是通用的?";
      root().dispatchEvent(makeInputEvent("beforeinput", {
        inputType: "insertFromComposition",
        data: finalText,
        isComposing: true,
        targetRange: staticRange(node, 0, 0),
      }));
      root().dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: finalText }));
    });
    await page.waitForTimeout(60);
    assert.deepEqual(pageErrors, []);
    assert.equal((await state()).text, "不同的agent是不是通用的?");
    const domText = await page.evaluate(() => document.querySelector(".token-editor-input").textContent);
    assert.equal(domText, "不同的agent是不是通用的?");
  } finally {
    await page.close();
  }
});

test("iOS 26 听写组合会话：局部组合确认提交时保留插入的最终文本", async () => {
  const { page, cdp, state, pageErrors } = await openIOSProbe();
  try {
    await cdp.send("Input.insertText", { text: "前缀：agent" });
    await page.evaluate(() => {
      const { root, textNode, makeInputEvent, staticRange, selectDom } = window.__dictation;
      const node = textNode();
      selectDom(node, 3, 8);
      const deleteEvent = makeInputEvent("beforeinput", {
        inputType: "deleteContent",
        targetRange: staticRange(node, 3, 8),
      });
      root().dispatchEvent(deleteEvent);
      if (!deleteEvent.defaultPrevented) {
        node.data = "前缀：";
        selectDom(node, 3, 3);
        root().dispatchEvent(makeInputEvent("input", { inputType: "deleteContent" }));
      }
      root().dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "agent" }));
      root().dispatchEvent(makeInputEvent("beforeinput", {
        inputType: "insertCompositionText",
        data: "A",
        isComposing: true,
        cancelable: false,
        targetRange: staticRange(node, 3, 3),
      }));
      node.data = "前缀：A";
      selectDom(node, 4, 4);
      root().dispatchEvent(makeInputEvent("input", { inputType: "insertCompositionText", data: "A", isComposing: true }));
    });
    await page.waitForTimeout(60);
    assert.equal((await state()).text, "前缀：A");

    await page.evaluate(() => {
      const { root, textNode, makeInputEvent, staticRange, selectDom } = window.__dictation;
      const node = textNode();
      selectDom(node, 3, 4);
      root().dispatchEvent(makeInputEvent("beforeinput", {
        inputType: "deleteCompositionText",
        isComposing: true,
        cancelable: false,
        targetRange: staticRange(node, 3, 4),
      }));
      node.data = "前缀：";
      selectDom(node, 3, 3);
      root().dispatchEvent(makeInputEvent("input", { inputType: "deleteCompositionText", isComposing: true }));
      const finalText = "agent";
      root().dispatchEvent(makeInputEvent("beforeinput", {
        inputType: "insertFromComposition",
        data: finalText,
        isComposing: true,
        targetRange: staticRange(node, 3, 3),
      }));
      root().dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: finalText }));
    });
    await page.waitForTimeout(60);
    assert.deepEqual(pageErrors, []);
    assert.equal((await state()).text, "前缀：agent");
  } finally {
    await page.close();
  }
});

test("iOS 听写未分类 beforeinput（空 inputType）交给浏览器原生落字", async () => {
  const { page, cdp, state, pageErrors } = await openIOSProbe();
  try {
    await cdp.send("Input.insertText", { text: "hello" });
    const prevented = await page.evaluate(() => {
      const { root, textNode, makeInputEvent, staticRange, selectDom } = window.__dictation;
      const node = textNode();
      selectDom(node, 5, 5);
      const event = makeInputEvent("beforeinput", {
        inputType: "",
        targetRange: staticRange(node, 5, 5),
      });
      root().dispatchEvent(event);
      if (!event.defaultPrevented) {
        node.data = "hello world";
        selectDom(node, 11, 11);
        root().dispatchEvent(makeInputEvent("input", { inputType: "" }));
      }
      return event.defaultPrevented;
    });
    assert.equal(prevented, false);
    await page.waitForTimeout(60);
    assert.deepEqual(pageErrors, []);
    assert.equal((await state()).text, "hello world");
  } finally {
    await page.close();
  }
});
