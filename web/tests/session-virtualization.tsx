import React, { useState } from 'react';
import { createRoot } from 'react-dom/client';
import { SessionViewer } from '../src/components/SessionViewer';
import { I18nProvider } from '../src/i18n';
import { sessionService } from '../src/services/session';
// SessionViewer uses a flex-direction: column-reverse scroller (bottom = 0,
// top = -(scrollHeight - clientHeight)). These helpers express test gestures
// and assertions in those coordinates.
const maxScrollOf = (el: HTMLElement) => Math.max(0, el.scrollHeight - el.clientHeight);
const bottomGapOf = (el: HTMLElement) => Math.max(0, -el.scrollTop);
const topGapOf = (el: HTMLElement) => Math.max(0, maxScrollOf(el) + el.scrollTop);
const clampRev = (el: HTMLElement, top: number) => Math.max(-maxScrollOf(el), Math.min(0, top));
const scrollUpBy = (el: HTMLElement, delta: number) => clampRev(el, el.scrollTop - delta);

let requests = 0;
let detailDelay = 0;
sessionService.getToolCall = async (_root, _session, callId) => {
  requests++;
  if (detailDelay > 0) await new Promise((resolve) => setTimeout(resolve, detailDelay));
  return {callId, kind: 'read', title: callId, status: 'complete', content: [{type:'text',text:'REMOTE DETAIL '+callId+'\n'+('detail line\n'.repeat(80))}]};
};
// Inline message editing regenerates through this endpoint; no backend here.
sessionService.editMessage = async () => {};
// Streamed content updates bump SessionViewer's stream version; a bare
// replaceSession represents a re-sync / rebuild instead. Checks that grow the
// reply while following should dispatch the real event too.
const dispatchStreamChunk = (key: string, content = "") =>
  (sessionService as any).dispatchDecrypted("session.stream", key, {
    root_id: "test",
    event: { type: "message_chunk", data: { content } },
  }, {});
const exchanges = Array.from({length: 30}, (_, i) => [
  {seq:i*2+1,role:'user',content:'User question '+i,timestamp:'2026-09-28T00:00:00Z'},
  {seq:i*2+2,role:'agent',content:'Agent answer '+i,timestamp:'2026-09-28T00:00:01Z'},
]).flat();
const exchange_aux = Object.fromEntries(Array.from({length:30},(_,i)=>[i*2+2,Array.from({length:100},(_,j)=>({seq:i*2+2,line:0,toolcall:{callId:`call-${i}-${j}`,kind:'read',status:'complete',title:`Tool ${i}-${j}`,meta:{}}}))]));
function Check() {
  const [session,setSession]=useState<any>({key:'virtual-test',exchanges,exchange_aux});
  const [target,setTarget]=useState(0);
  const [shown,setShown]=useState(true);
  Object.assign(window,{check:{requests:()=>requests,jump:(seq:number)=>setTarget(seq),toggle:()=>setShown(x=>!x),append:()=>setSession((s:any)=>({...s,exchanges:[...s.exchanges,{seq:s.exchanges.length+1,role:'agent',content:'APPENDED '+s.exchanges.length,timestamp:'2026-09-28T00:00:02Z'}]}))}});
  Object.assign((window as any).check, {
    replaceSession: (next: any) => { setTarget(0); setSession(next); },
    setDetailDelay: (ms: number) => { detailDelay = ms; },
    question: () => setSession((s: any) => ({...s, pending: true, exchanges: [...s.exchanges, {
      role: 'tool', content: '', toolCall: {
        callId: 'question', kind: 'ask_user', status: 'running',
        meta: {questions: [{question: 'Draft retention check'}]},
      },
    }]})),
    short: () => setSession({key:'short-test',exchanges:exchanges.slice(0,2),exchange_aux:{2:[
      {seq:2,line:0,toolcall:{callId:'edit',kind:'edit',status:'complete',title:'Large edit',content:[{type:'diff',path:'example.ts',oldText:'old line\n'.repeat(400),newText:'NEW DIFF LINE\n'.repeat(400)}]}},
      {seq:2,line:0,toolcall:{callId:'shell',kind:'execute',status:'complete',title:'Shell',meta:{source:'userShell',command:'echo ready'},content:[{type:'text',text:'SHELL READY'}]}},
    ]}}),
  });
  return <I18nProvider><div style={{height:'100vh',display:'flex',flexDirection:'column'}}>{shown && <SessionViewer session={session} rootId="test" targetSeq={target}/>}</div></I18nProvider>;
}
createRoot(document.getElementById('root')!).render(<Check/>);

Object.assign(window, { runStreamingTextChecks: async () => {
  const settle = () => new Promise(resolve => setTimeout(resolve, 80));
  for (const long of [false, true]) {
    const prefix = long ? exchanges : exchanges.slice(0, 1);
    let content = 'Stable paragraph\n\n```js\nconst answer = 42;\n```\n\nStreaming';
    const update = (step: number) => (window as any).check.replaceSession({
      key: `streaming-${long}`, exchange_aux: long ? exchange_aux : {},
      exchanges: [...prefix, {seq: 999, role: 'agent', content, timestamp: `2026-09-29T00:00:${String(step).padStart(2, '0')}Z`}],
    });
    update(0);
    await settle();
    const row = document.querySelector('[data-session-seq="999"]')!;
    const markdown = row?.querySelector('.markdown-viewer');
    const paragraph = markdown?.querySelector('p');
    const code = markdown?.querySelector('pre');
    if (!row || !markdown || !paragraph || !code) throw new Error('Missing streaming fixture nodes');
    for (let step = 1; step <= 16; step++) {
      content += ` chunk ${step}`;
      update(step);
      await settle();
      if (document.querySelector('[data-session-seq="999"]') !== row) throw new Error(`Streaming row remounted (virtual=${long})`);
      if (row.querySelector('.markdown-viewer') !== markdown || markdown.querySelector('p') !== paragraph || markdown.querySelector('pre') !== code) {
        throw new Error(`Unchanged Markdown nodes remounted (virtual=${long})`);
      }
      if (!markdown.textContent?.includes(`chunk ${step}`)) throw new Error('Streaming content did not update');
    }
  }
  return {passed: true, modes: ['short', 'virtual'], updatesPerMode: 16};
}});

Object.assign(window, { runScrollIntentChecks: async () => {
  const settle = (ms = 250) => new Promise(resolve => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const el = [...document.querySelectorAll('div')].find(node => getComputedStyle(node).overflowY === 'auto')!;
  const gap = () => bottomGapOf(el);
  await settle();
  for (const input of ['wheel', 'touch']) {
    el.scrollTop = el.scrollHeight;
    await settle();
    if (input === 'touch') {
      el.dispatchEvent(new TouchEvent('touchstart', {bubbles: true, touches: [new Touch({identifier: 1, target: el, clientY: 200})]}));
    }
    for (let step = 1; step <= 12; step++) {
      if (input === 'wheel') {
        el.dispatchEvent(new WheelEvent('wheel', {bubbles: true, deltaY: -5}));
      } else {
        el.dispatchEvent(new TouchEvent('touchmove', {bubbles: true, touches: [new Touch({identifier: 1, target: el, clientY: 200 + step * 5})]}));
      }
      el.scrollTop -= 5;
      await settle(40);
      assert(gap() >= 4, `${input}: small upward scroll snapped back to bottom`);
    }
    if (input === 'touch') el.dispatchEvent(new TouchEvent('touchend', {bubbles: true, touches: []}));
    assert(gap() >= 45, `${input}: slow upward scrolling made no progress`);
    const top = el.scrollTop;
    (window as any).check.append();
    window.dispatchEvent(new Event('mindfs:safe-area-updated'));
    await settle();
    assert(Math.abs(el.scrollTop - top) < 2, `${input}: append/viewport change stole reading position`);
    el.scrollTop = el.scrollHeight;
    await settle();
    (window as any).check.append();
    await settle();
    assert(gap() < 2, `${input}: returning to bottom did not resume following`);

    // Gestures that never move the view off the tail (lateral swipe, finger
    // jitter, stray wheel tick) must not surface the jump button or leave
    // following paused.
    const jumpButton = () =>
      document.querySelector('[data-mindfs-jump-latest="1"]') ||
      [...document.querySelectorAll('button')].find((node) =>
        /回到底部最新消息|Jump to latest message/.test(node.getAttribute('aria-label') || ''),
      );
    assert(!jumpButton(), `${input}: jump button visible at the tail`);
    if (input === 'touch') {
      const fireTouch = (type: string, clientX: number, clientY: number) =>
        el.dispatchEvent(new TouchEvent(type, {
          bubbles: true,
          cancelable: true,
          touches: type === 'touchend'
            ? []
            : [new Touch({identifier: 1, target: el, clientX, clientY})],
        }));
      fireTouch('touchstart', 100, 300);
      fireTouch('touchmove', 160, 300);
      fireTouch('touchmove', 220, 301); // lateral swipe with 1px downward drift
      fireTouch('touchend', 220, 301);
      await settle();
      assert(!jumpButton(), `${input}: lateral swipe at the tail surfaced the jump button`);
      fireTouch('touchstart', 100, 300);
      fireTouch('touchmove', 100, 303); // 3px finger jitter
      fireTouch('touchend', 100, 303);
    } else {
      el.dispatchEvent(new WheelEvent('wheel', {bubbles: true, deltaY: -5}));
    }
    await settle();
    assert(!jumpButton(), `${input}: tail gesture surfaced the jump button`);
    (window as any).check.append();
    await settle();
    assert(gap() < 2, `${input}: tail gesture stopped following`);

    // The end of an overscroll bounce reads as upward movement while the
    // viewport is back at the tail. Following must stay on and the jump
    // button must hide immediately, without waiting for the settle timer.
    el.scrollTop -= 3;
    await settle(80);
    assert(!jumpButton(), `${input}: tail bounce surfaced the jump button`);
    (window as any).check.append();
    await settle(80);
    assert(gap() < 2, `${input}: tail bounce should resume following immediately`);
  }
  return {passed: true, inputs: ['wheel', 'touch'], upwardSteps: 12};
}});

// A streamed append must not re-arm tail-following while the reader has
// explicitly paused inside the tail slop. iOS touch scrolls move only a few
// pixels per event; before the pause guard, the next scroll event re-armed
// following (rawDistance <= 8px) and the following chunk dragged the viewport
// back to the tail. Returning to the bottom must still resume following.
Object.assign(window, { runStreamingAppendChecks: async () => {
  const settle = (ms = 250) => new Promise(resolve => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const el = [...document.querySelectorAll('div')].find(node => getComputedStyle(node).overflowY === 'auto')!;
  const gap = () => bottomGapOf(el);
  const pressBack = (input: string) => {
    if (input === 'wheel') {
      el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -5 }));
    } else {
      const fire = (type: string, clientY: number) => el.dispatchEvent(new TouchEvent(type, {
        bubbles: true,
        cancelable: true,
        touches: type === 'touchend' ? [] : [new Touch({ identifier: 1, target: el, clientY })],
      }));
      fire('touchstart', 300);
      fire('touchmove', 305); // finger moves down = scroll toward older messages
      fire('touchend', 305);
    }
    el.scrollTop = scrollUpBy(el, 4); // still inside the 8px slop
  };
  (window as any).check.replaceSession({
    key: 'streaming-append', exchanges, exchange_aux: {},
  });
  await settle(300);
  assert(gap() < 2, 'fixture should start at the tail');
  for (const input of ['wheel', 'touch']) {
    el.scrollTop = el.scrollHeight;
    await settle();
    pressBack(input);
    await settle(40);
    const pausedTop = el.scrollTop;
    assert(gap() > 2, `${input}: pause should move the viewport off the tail`);
    (window as any).check.append();
    await settle(80);
    assert(Math.abs(el.scrollTop - pausedTop) < 2, `${input}: streaming append dragged the reader back to the tail`);
    assert(gap() > 2, `${input}: viewport snapped to the bottom`);
    el.scrollTop = el.scrollHeight;
    await settle();
    (window as any).check.append();
    await settle();
    assert(gap() < 2, `${input}: returning to the tail should resume following`);
  }
  return { passed: true, inputs: ['wheel', 'touch'] };
}});

// An expanded card that still needs remote details must not collapse (or
// re-fetch its way through a loading row) when the tool call receives a
// streamed update. It used to blank loadedToolCall on every meta/content
// identity change, so the card shrank to its loading row and grew back on
// each update: near the tail the transcript bounced up and down repeatedly.
Object.assign(window, { runExpandedToolUpdateChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const scroller = () => [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto')!;
  const baseExchanges: any[] = [];
  for (let i = 0; i < 60; i += 1) {
    baseExchanges.push({ seq: i * 2 + 1, role: 'user', content: `Question ${i}\n` + 'body\n'.repeat(8), timestamp: '2026-09-28T00:00:00Z' });
    baseExchanges.push({ seq: i * 2 + 2, role: 'agent', content: `Answer ${i}\n` + 'detail\n'.repeat(8), timestamp: '2026-09-28T00:00:01Z' });
  }
  const lastSeq = baseExchanges[baseExchanges.length - 1].seq;
  const build = (step: number) => {
    const exchanges = [...baseExchanges];
    const last = exchanges[exchanges.length - 1];
    exchanges[exchanges.length - 1] = { ...last, content: `${last.content}\nstream step ${step}` };
    return {
      key: 'expanded-update',
      exchanges,
      exchange_aux: {
        [String(lastSeq)]: [{
          seq: lastSeq,
          line: 0,
          toolcall: {
            callId: 'expanded-update-tool',
            kind: 'read',
            status: 'running',
            title: 'Updating tool',
            meta: { progress: `step ${step}` },
          },
        }],
      },
    };
  };
  const api = (window as any).check;
  const el = scroller();
  api.setDetailDelay(150);
  try {
    api.replaceSession(build(-1));
    await settle(500);
    el.scrollTop = el.scrollHeight;
    await settle(400);
    el.scrollTop = el.scrollHeight;
    await settle(250);
    const button = [...document.querySelectorAll('button')].find((node) => (node.textContent || '').includes('Updating tool'));
    assert(!!button, 'missing updating tool card');
    button!.click();
    await settle(700);
    assert(document.body.innerText.includes('REMOTE DETAIL expanded-update-tool'), 'expanding should load remote details');
    const card = button!.parentElement!;
    const expandedHeight = Math.round(card.getBoundingClientRect().height);
    assert(expandedHeight > 200, `expanded card should show details (height ${expandedHeight})`);
    const samples: { top: number; height: number; details: boolean }[] = [];
    const sample = () => samples.push({
      top: Math.round(el.scrollTop),
      height: Math.round(card.getBoundingClientRect().height),
      details: document.body.innerText.includes('REMOTE DETAIL expanded-update-tool'),
    });
    sample();
    for (let step = 0; step < 6; step += 1) {
      api.replaceSession(build(step));
      for (let i = 0; i < 4; i += 1) {
        await settle(60);
        sample();
      }
    }
    const collapsed = samples.filter((item) => item.height < expandedHeight - 40);
    assert(collapsed.length === 0, `expanded card collapsed during ${collapsed.length}/${samples.length} stream updates`);
    assert(samples.every((item) => item.details), 'remote details disappeared during a stream update');
    let reversals = 0;
    let lastDirection = 0;
    for (let i = 1; i < samples.length; i += 1) {
      const direction = Math.sign(samples[i].top - samples[i - 1].top);
      if (direction !== 0 && lastDirection !== 0 && direction !== lastDirection) reversals += 1;
      if (direction !== 0) lastDirection = direction;
    }
    assert(reversals < 2, `transcript oscillated during expanded-card updates (${reversals} reversals)`);
    return { passed: true, expandedHeight, samples: samples.length, reversals };
  } finally {
    api.setDetailDelay(0);
  }
}});

// Row estimates must be close to the real heights. Collapsed thinking rows
// are ~36px but were estimated at 160px, so a thought-heavy session mounted
// rows 120px apart while measurements lagged: the reader saw large blank
// bands between rows and the virtual scroll range was nearly twice the real
// Thought-heavy long sessions mount only a bounded turn-aligned window in
// normal DOM flow, auto-preload earlier rows when approaching the top (without
// jumping to the bottom on iOS touch), and preserve the anchored row on both
// auto-preload and explicit button clicks.
Object.assign(window, { runTimelineEstimateChecks: async () => {
  const settle = (ms = 300) => new Promise(resolve => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const thoughtCount = 300;
  (window as any).check.replaceSession({
    key: 'windowed-thought-test',
    exchanges: [
      { seq: 1, role: 'user', content: 'Windowed test', timestamp: '2026-09-28T00:00:00Z' },
      { seq: 2, role: 'agent', content: '', timestamp: '2026-09-28T00:00:01Z' },
    ],
    exchange_aux: {
      2: Array.from({ length: thoughtCount }, (_, index) => ({
        seq: 2,
        line: 0,
        thought: `Reasoning step ${index} ` + 'detail '.repeat(20),
        thought_id: `thought-${index}`,
      })),
    },
  });
  await settle(600);
  const scroller = [...document.querySelectorAll('div')].find((node) =>
    getComputedStyle(node).overflowY === 'auto' && node.querySelector('[data-timeline-index]')) as HTMLElement | undefined;
  assert(!!scroller, 'thought-heavy timeline should mount');
  const initialRows = scroller!.querySelectorAll('[data-timeline-index]').length;
  assert(initialRows > 0 && initialRows <= 120, `expected bounded initial window, got ${initialRows} rows`);
  assert(!!scroller!.querySelector('[data-mindfs-load-earlier="1"]'), 'expected load-earlier button for windowed history');

  const gap = () => Math.round(bottomGapOf(scroller!));
  const fireTouch = (type: string, clientY: number) => scroller!.dispatchEvent(new TouchEvent(type, {
    bubbles: true,
    cancelable: true,
    touches: type === 'touchend' ? [] : [new Touch({ identifier: 1, target: scroller!, clientY })],
  }));

  // Simulate an iOS PWA touch scroll from the bottom into the approaching-top
  // zone (scrollTop = 260, well before hitting 0). After touchend, earlier
  // rows must preload automatically without shifting the viewport or jumping
  // back to the bottom.
  fireTouch('touchstart', 300);
  fireTouch('touchmove', 380);
  scroller!.scrollTop = -(maxScrollOf(scroller!) - 260);
  const scrollerTop = scroller!.getBoundingClientRect().top;
  const autoAnchor = [...scroller!.querySelectorAll<HTMLElement>('[data-timeline-index]')]
    .find((node) => node.getBoundingClientRect().bottom > scrollerTop + 4)!;
  const autoAnchorKey = autoAnchor.dataset.anchorKey!;
  const autoBeforeTop = autoAnchor.getBoundingClientRect().top - scrollerTop;
  fireTouch('touchend', 380);
  await settle(450);

  const afterAutoRows = scroller!.querySelectorAll('[data-timeline-index]').length;
  assert(afterAutoRows > initialRows, `approaching top should auto-preload earlier rows (${initialRows} -> ${afterAutoRows})`);
  assert(afterAutoRows < thoughtCount, `approaching-top preload cascaded through the whole session (${afterAutoRows}/${thoughtCount})`);
  assert(topGapOf(scroller!) > 1000, `prepend did not extend top scroll range past the newly loaded batch (topGap=${topGapOf(scroller!)}px)`);
  assert(gap() > 500, `approaching-top preload jumped to bottom (${gap()}px from bottom)`);
  const afterAutoRow = [...scroller!.querySelectorAll<HTMLElement>('[data-anchor-key]')]
    .find((node) => node.dataset.anchorKey === autoAnchorKey);
  assert(!!afterAutoRow, 'anchored row should remain mounted after auto-preload');
  const autoShift = Math.round((afterAutoRow!.getBoundingClientRect().top - scrollerTop) - autoBeforeTop);
  assert(Math.abs(autoShift) <= 4, `approaching-top preload shifted viewport by ${autoShift}px`);

  // A follow-up touch gesture after prepend must NOT mistake the shifted
  // scrollTop for an unmoved tap and teleport to the bottom.
  fireTouch('touchstart', 300);
  fireTouch('touchmove', 310);
  fireTouch('touchend', 310);
  await settle(350);
  assert(gap() > 500, `follow-up touch after prepend jumped to bottom (${gap()}px from bottom)`);

  // Explicit click on the load-earlier button also preserves the anchored row.
  const loadEarlierBtn = scroller!.querySelector('[data-mindfs-load-earlier="1"]') as HTMLButtonElement | null;
  assert(!!loadEarlierBtn, 'expected load-earlier button for remaining history');
  const anchorRow = [...scroller!.querySelectorAll<HTMLElement>('[data-timeline-index]')]
    .find((node) => node.getBoundingClientRect().bottom > scrollerTop + 4)!;
  const anchorKey = anchorRow.dataset.anchorKey!;
  const beforeTop = anchorRow.getBoundingClientRect().top - scrollerTop;
  loadEarlierBtn!.click();
  await settle(300);
  const afterRows = scroller!.querySelectorAll('[data-timeline-index]').length;
  assert(afterRows > afterAutoRows, `button load earlier should mount more rows (${afterAutoRows} -> ${afterRows})`);
  const afterRow = [...scroller!.querySelectorAll<HTMLElement>('[data-anchor-key]')]
    .find((node) => node.dataset.anchorKey === anchorKey);
  assert(!!afterRow, 'anchored row should remain mounted after button load earlier');
  const prependShift = Math.round((afterRow!.getBoundingClientRect().top - scrollerTop) - beforeTop);
  assert(Math.abs(prependShift) <= 4, `loading earlier shifted viewport by ${prependShift}px`);
  const scrollHeight = Math.round(scroller!.scrollHeight);
  return { passed: true, thoughtCount, initialRows, afterRows, prependShift, autoShift, scrollHeight };
}});

// In normal-flow turn windowing, dragging upward through long replies must have
// zero measurement drift under the finger and zero post-touch jump on iOS.
// Loading an earlier batch via the button must also preserve the reading row.
Object.assign(window, { runTextEstimateChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const line = "这是一个用来测试长会话在移动端 PWA 上滑不漂移、不乱跳的中文长段落，包含标点、代码以及一些 English words 混排。";
  const body = Array.from({ length: 30 }, () => line).join("\n\n");
  const exchanges: any[] = [];
  for (let i = 0; i < 60; i += 1) {
    exchanges.push({ seq: i * 2 + 1, role: "user", content: `问题 ${i}\n` + body, timestamp: "2026-09-28T00:00:00Z" });
    exchanges.push({ seq: i * 2 + 2, role: "agent", content: `回答 ${i}\n\n` + body, timestamp: "2026-09-28T00:00:01Z" });
  }
  (window as any).check.replaceSession({ key: "text-window-drag", exchanges, exchange_aux: {} });
  await settle(600);
  const el = [...document.querySelectorAll("div")].find((node) => getComputedStyle(node).overflowY === "auto")!;

  el.scrollTop = el.scrollHeight;
  await settle(300);
  const touch = (type: string, clientY: number) => el.dispatchEvent(new TouchEvent(type, {
    bubbles: true,
    cancelable: true,
    touches: type === "touchend" ? [] : [new Touch({ identifier: 1, target: el, clientY })],
  }));
  let reference: HTMLElement | null = null;
  let fingerY = 400;
  let fingerDrag = 0;
  touch("touchstart", fingerY);
  const flushStart = el.scrollTop;
  for (let step = 0; step < 8; step += 1) {
    if (!reference || !reference.isConnected) {
      const rows = [...el.querySelectorAll<HTMLElement>("[data-session-seq]")];
      reference = rows[rows.length - 1] || null;
    }
    const topBefore = reference ? reference.getBoundingClientRect().top : 0;
    const scrollBefore = el.scrollTop;
    el.scrollTop = scrollUpBy(el, 900);
    fingerY += 480;
    touch("touchmove", fingerY);
    await settle(140);
    if (reference) {
      fingerDrag += (reference.getBoundingClientRect().top - topBefore) - (scrollBefore - el.scrollTop);
      reference = reference.isConnected ? reference : null;
    }
  }
  const beforeRelease = el.scrollTop;
  touch("touchend", fingerY);
  await settle(500);
  const flushed = el.scrollTop - beforeRelease;
  assert(
    Math.abs(fingerDrag) < 20,
    `content slid ${Math.round(fingerDrag)}px under an upward drag`,
  );
  assert(
    Math.abs(flushed) < 20,
    `post-touch scroll jumped ${Math.round(flushed)}px after the touch`,
  );
  assert(flushStart > beforeRelease, "the drag should move the viewport toward older messages");

  // Verify jumping to an old turn opens a bounded context window and Jump-to-Latest
  // cleanly restores the tail window at the bottom.
  (window as any).check.jump(3);
  await settle(400);
  const oldTarget = el.querySelector<HTMLElement>('[data-session-seq="3"]');
  assert(!!oldTarget, "jumping to an early turn should mount its context window");
  assert(!!el.querySelector('[data-mindfs-load-newer="1"]'), "detached context window should show load-newer control");
  const jumpBtn = document.querySelector<HTMLButtonElement>('[data-mindfs-jump-latest="1"]');
  assert(!!jumpBtn, "detached context window should show jump-to-bottom button");
  jumpBtn!.click();
  await settle(400);
  const gap = Math.round(bottomGapOf(el));
  assert(gap < 4, `jump to latest from detached window left ${gap}px gap`);
  assert(!el.querySelector('[data-mindfs-load-newer="1"]'), "tail window should be attached to latest");

  return {
    passed: true,
    estimateError: 0,
    fingerDrag: Math.round(fingerDrag),
    flushed: Math.round(flushed),
  };
}});

// Content can grow after the timeline render that would normally scroll the
// transcript: Markdown highlighting, images, diagrams, code blocks and late
// stream chunks settle a frame or more later. For a short first conversation
// there is no virtualizer scroll-body event to re-anchor the tail, so the rest
// of the reply landed below the viewport and no jump button appeared until the
// reader scrolled. Growth while following must keep the tail pinned; growth
// while paused must surface the jump button without a scroll event.
Object.assign(window, { runContentGrowthChecks: async () => {
  const settle = (ms = 300) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  (window as any).check.replaceSession({
    key: "content-growth",
    exchanges: [
      { seq: 1, role: "user", content: "问题", timestamp: "2026-09-28T00:00:00Z" },
      { seq: 2, role: "agent", content: "回答\n\n" + "段落内容\n\n".repeat(5), timestamp: "2026-09-28T00:00:01Z" },
    ],
    exchange_aux: {},
  });
  await settle(600);
  const el = [...document.querySelectorAll("div")].find((node) => getComputedStyle(node).overflowY === "auto") as HTMLElement;
  const gap = () => Math.round(bottomGapOf(el));
  const jumpButton = () => !!(document.querySelector('[data-mindfs-jump-latest="1"]') || [...document.querySelectorAll("button")].find((node) => /回到底部最新消息|Jump to latest message/.test(node.getAttribute("aria-label") || "")));
  assert(gap() < 2, "fixture should start at the tail");
  const row = el.querySelector<HTMLElement>('[data-session-seq="2"]');
  assert(!!row, "missing reply row");
  const grow = () => {
    const node = document.createElement("div");
    node.style.height = "600px";
    node.setAttribute("data-growth", "1");
    row!.appendChild(node);
  };

  // Late growth while following: no timeline change, no scroll event.
  grow();
  await settle(400);
  assert(gap() < 2, `late content growth left ${gap()}px below the viewport`);

  // Pause at the tail without moving the view, then grow the content before
  // the settle timer re-arms following. The jump button must appear while the
  // visible text stays still (distance from top unchanged).
  el.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: -5 }));
  const pausedTop = topGapOf(el);
  grow();
  await settle(400);
  assert(
    Math.abs(topGapOf(el) - pausedTop) < 2,
    `content growth moved a paused reader (${Math.round(pausedTop)} -> ${Math.round(topGapOf(el))})`,
  );
  assert(!!jumpButton(), "jump-to-latest did not appear when content grew below a paused reader");
  return { passed: true, gap: gap(), pausedTop: Math.round(pausedTop) };
}});

// When a turn finishes, the App re-syncs the persisted exchanges. The
// streaming representation can contain transient rows the persisted history
// does not (for example an optimistic copy of the user message), and the
// virtualizer does not compensate for rows removed above the viewport — the
// text under a paused reader jumps. The viewer pins the top visible row across
// that completion window and must let go as soon as the reader scrolls.
Object.assign(window, { runCompletionAnchorChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const line = "这是一段用于复现回复完成时页面跳动的中文内容，包含 English words 和标点。";
  const reply = Array.from({ length: 60 }, (_, i) => `段落 ${i}：` + line).join("\n\n");
  const exchanges: any[] = [];
  for (let i = 0; i < 60; i += 1) {
    exchanges.push({ seq: i * 2 + 1, role: "user", content: `问题 ${i}\n` + line.repeat(3), timestamp: "2026-09-28T00:00:00Z" });
    exchanges.push({ seq: i * 2 + 2, role: "agent", content: `回答 ${i}\n\n` + line.repeat(6), timestamp: "2026-09-28T00:00:01Z" });
  }
  const user = { seq: 121, role: "user", content: "请详细解释", timestamp: "2026-09-28T00:01:00Z" };
  const optimisticCopy = { role: "user", content: "请详细解释", timestamp: "2026-09-28T00:01:00Z" };
  const streaming = [...exchanges, optimisticCopy, user, { role: "agent", content: reply, timestamp: "2026-09-28T00:01:01Z" }];
  const completed = [...exchanges, user, { seq: 122, role: "agent", content: reply, timestamp: "2026-09-28T00:01:01Z" }];
  const key = "completion-anchor";
  (window as any).check.replaceSession({ key, pending: true, exchanges: streaming, exchange_aux: {} });
  (sessionService as any).dispatchDecrypted("session.stream", key, {
    root_id: "test",
    event: { type: "message_chunk", data: { content: reply } },
  }, {});
  await settle(700);
  const el = [...document.querySelectorAll("div")].find((node) => getComputedStyle(node).overflowY === "auto") as HTMLElement;
  el.scrollTop = el.scrollHeight;
  await settle(500);
  el.scrollTop = el.scrollHeight;
  await settle(300);
  const replyRow = [...el.querySelectorAll<HTMLElement>("[data-timeline-index]")].find((node) =>
    node.querySelector(".markdown-viewer")?.textContent?.includes("段落 0："));
  assert(!!replyRow, "missing streaming reply row");
  const elRect = el.getBoundingClientRect();
  el.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: -5 }));
  el.scrollTop = clampRev(el, el.scrollTop + (replyRow!.getBoundingClientRect().top - elRect.top) - 40);
  await settle(400);
  const anchorMarkdown = () =>
    [...el.querySelectorAll<HTMLElement>(".markdown-viewer")].find((node) => node.textContent?.includes("段落 0："));
  const beforeTop = anchorMarkdown()!.getBoundingClientRect().top;

  (sessionService as any).dispatchDecrypted("session.done", key, { root_id: "test" }, {});
  (window as any).check.replaceSession({ key, exchanges: completed, exchange_aux: {} });
  await settle(700);
  const anchor = anchorMarkdown();
  assert(!!anchor, "reply disappeared after completion");
  const anchorShift = anchor!.getBoundingClientRect().top - beforeTop;
  assert(
    Math.abs(anchorShift) < 6,
    `completion moved the reading anchor by ${Math.round(anchorShift)}px`,
  );

  // The hold must yield to a reader gesture inside the settle window.
  el.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 5 }));
  const userTop = scrollUpBy(el, 240);
  el.scrollTop = userTop;
  await settle(300);
  // A few pixels of virtualizer measurement drift are fine; being dragged
  // back to the pinned offset would be hundreds of pixels.
  assert(
    Math.abs(el.scrollTop - userTop) < 16,
    `completion anchor overrode a user scroll (${Math.round(userTop)} -> ${Math.round(el.scrollTop)})`,
  );
  return {
    passed: true,
    anchorShift: Math.round(anchorShift),
    userScrollKept: Math.round(topGapOf(el)),
  };
}});

// The quick user-message popup must not re-center itself on every streamed
// chunk. It used to rerun its "scroll the active row into view" effect
// whenever the timeline reader identity changed, fighting a user who was
// scrolling the popup while the reply kept generating.
Object.assign(window, { runSummaryPopupChecks: async () => {
  const settle = (ms = 250) => new Promise(resolve => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  (window as any).check.replaceSession({
    key: 'summary-popup', exchanges, exchange_aux: {},
  });
  await settle(300);
  const toggle = document.querySelector<HTMLElement>('[data-mindfs-user-summary="1"] button');
  assert(!!toggle, 'missing user-summary toggle');
  toggle!.click();
  await settle();
  const row = document.querySelector<HTMLElement>('[data-user-summary-index]');
  assert(!!row, 'user-summary popup did not open');
  const scroller = row!.parentElement!.parentElement as HTMLElement;
  const maxTop = Math.max(0, scroller.scrollHeight - scroller.clientHeight);
  assert(maxTop > 0, 'user-summary popup should be scrollable');
  const centered = scroller.scrollTop;
  scroller.scrollTop = centered > maxTop / 2
    ? Math.max(0, centered - 80)
    : Math.min(maxTop, centered + 80);
  const manualTop = scroller.scrollTop;
  assert(Math.abs(manualTop - centered) > 2, 'could not move the summary popup away from the active row');
  (window as any).check.append();
  await settle(120);
  assert(
    Math.abs(scroller.scrollTop - manualTop) < 2,
    `streamed append re-centered the summary popup (${Math.round(manualTop)} -> ${Math.round(scroller.scrollTop)})`,
  );
  return { passed: true, manualTop: Math.round(manualTop) };
}});

// Guards the transcript tail clearance: at the bottom the floating
// user-message-summary control (and its count badge) must sit below the last
// visible message so the right edge of a reply is clear of the button.
Object.assign(window, { runTailClearanceChecks: async () => {
  const settle = (ms = 300) => new Promise(resolve => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const scroller = () => [...document.querySelectorAll('div')].find(node => getComputedStyle(node).overflowY === 'auto')!;
  const el = scroller();
  el.scrollTop = el.scrollHeight;
  await settle();

  const summary = document.querySelector('[data-mindfs-user-summary="1"]') as HTMLElement | null;
  const count = document.querySelector('[data-mindfs-user-summary-count="1"]') as HTMLElement | null;
  assert(!!summary && !!count, 'Missing user-summary control');
  const rows = [...document.querySelectorAll<HTMLElement>('[data-session-seq]')];
  assert(rows.length > 0, 'Missing transcript rows');
  const transcriptBottom = Math.max(...rows.map(node => node.getBoundingClientRect().bottom));
  const controlsTop = Math.min(
    summary!.getBoundingClientRect().top,
    count!.getBoundingClientRect().top,
  );
  assert(
    transcriptBottom <= controlsTop,
    `Transcript tail (${Math.round(transcriptBottom)}px) overlaps summary controls (top ${Math.round(controlsTop)}px)`,
  );
  return {passed: true, clearance: Math.round(controlsTop - transcriptBottom)};
}});

// Guards the layout-mode swap: when tools push the timeline across the
// 100-item virtualization threshold while the reader is paused, the reading
// offset must survive. The virtualizer rebuilds its scroll body from size
// estimates; without recording the regular list's measured heights the
// transcript resets to the first message.
Object.assign(window, { runVirtualizationSwitchChecks: async () => {
  const settle = (ms = 400) => new Promise(resolve => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const scroller = () => [...document.querySelectorAll('div')].find(node => getComputedStyle(node).overflowY === 'auto')!;
  const el = scroller();
  const tall = (i: number, role: string) =>
    `${role} ${i}\n` + Array.from({ length: 24 }, (_, line) => `Line ${line} of a fairly tall message for ${role} ${i}`).join('\n\n');
  const exchanges: any[] = [];
  for (let i = 0; i < 48; i += 1) {
    exchanges.push({ seq: i * 2 + 1, role: 'user', content: tall(i, 'user'), timestamp: '2026-09-28T00:00:00Z' });
    exchanges.push({ seq: i * 2 + 2, role: 'agent', content: tall(i, 'agent'), timestamp: '2026-09-28T00:00:01Z' });
  }
  (window as any).check.replaceSession({ key: 'switch-test', exchanges, exchange_aux: {} });
  await settle();
  el.scrollTop = el.scrollHeight;
  await settle();
  el.scrollTop = clampRev(el, -4000);
  await settle();
  const readingTop = el.scrollTop;

  const busy = [...exchanges, { seq: 97, role: 'user', content: 'Cross the old 100-item threshold', timestamp: '2026-09-28T00:01:00Z' }];
  for (let i = 0; i < 4; i += 1) {
    busy.push({ role: 'tool', content: '', toolCall: { callId: `switch-${i}`, kind: 'read', status: 'complete', title: `Tool ${i}`, meta: {} }, timestamp: `2026-09-28T00:01:0${i + 2}Z` });
  }
  (window as any).check.replaceSession({ key: 'switch-test', exchanges: busy, exchange_aux: {} });
  await settle(500);
  const after = el.scrollTop;
  assert(
    Math.abs(after - readingTop) < 8,
    `Reading offset moved across growth past 100 items: ${Math.round(readingTop)} -> ${Math.round(after)}`,
  );
  return { passed: true, before: Math.round(readingTop), after: Math.round(after) };
}});

// Run via a browser console or agent-browser eval. No server/agent data is used.
Object.assign(window, { runVirtualizationChecks: async () => {
  const api = () => (window as any).check;
  const settle = () => new Promise(resolve => setTimeout(resolve, 400));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const scroller = () => [...document.querySelectorAll('div')].find(node => getComputedStyle(node).overflowY === 'auto')!;
  const rows = () => document.querySelectorAll('[data-timeline-index]').length;
  await settle();
  assert(rows() > 0 && rows() <= 120, 'Only bounded window rows should mount');
  const initialRows = rows();
  assert(bottomGapOf(scroller()) < 2, 'Initial view should be at bottom');
  assert(requests === 0, 'Collapsed cards should not load remote details');
  api().jump(21);
  await settle();
  const target = document.querySelector('[data-session-seq="21"]')!;
  assert(!!target && target.getBoundingClientRect().top > 0 && target.getBoundingClientRect().bottom < innerHeight, 'Search target should be visible');
  const tool = [...document.querySelectorAll('button')].find(node => node.textContent?.trim() === 'Tool 10-0')!;
  tool.click();
  await settle();
  assert(requests === 1 && document.body.innerText.includes('REMOTE DETAIL call-10-0'), 'Expanding should load details');
  api().jump(41);
  await settle();
  assert(!document.body.innerText.includes('REMOTE DETAIL call-10-0'), 'Offscreen details should unmount');
  api().jump(21);
  await settle();
  assert(requests === 1 && document.body.innerText.includes('REMOTE DETAIL call-10-0'), 'Expansion and cached details should survive remount');
  const readingTop = scroller().scrollTop;
  api().append();
  await settle();
  assert(Math.abs(scroller().scrollTop - readingTop) < 2, 'Appending should preserve reading position');
  // Re-entering constructs a new viewer without mounting the full history.
  api().toggle();
  await settle();
  api().jump(0);
  api().toggle();
  await settle();
  assert(rows() > 0 && rows() <= 120, 'Re-entry should remain windowed');
  api().append();
  await settle();
  assert(bottomGapOf(scroller()) < 2, 'Appending at bottom should follow the tail');
  const finalRows = rows();
  api().question();
  await settle();
  const draft = document.querySelector('textarea');
  assert(!!draft, 'Pending question should display its input');
  api().jump(0);
  api().short();
  await settle();
  assert(!document.querySelector('[data-mindfs-load-earlier="1"]'), 'Short sessions should render completely without a load-earlier bar');
  assert(!document.body.innerText.includes('NEW DIFF LINE'), 'Folded diff should not render');
  assert(document.body.innerText.includes('SHELL READY'), 'User shell should still expand by default');
  [...document.querySelectorAll('button')].find(node => node.textContent?.includes('Large edit'))!.click();
  await settle();
  assert(document.body.innerText.includes('NEW DIFF LINE'), 'Expanded diff should render');
  assert(requests === 1, 'Local diff and shell output should not request remote details');
  return {passed: true, toolCalls: 3000, initialRows, finalRows, detailRequests: requests};
}});

// A tool call can be persisted twice: a turn that is interrupted while the call
// is still running records the start, and the completion lands in the next
// turn's exchange. Both occurrences share a server callId. Using that id as the
// timeline identity gave React two children with the same key, so expanding one
// card could reuse the other card's state, and the virtualizer's size cache
// (keyed by the same id) positioned the rows on top of each other. Each
// occurrence must keep a distinct timeline/render identity.
Object.assign(window, { runDuplicateCallIdChecks: async () => {
  const settle = (ms = 300) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const scroller = () => [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto')!;
  const filler = Array.from({ length: 110 }, (_, index) => ({
    seq: 2,
    line: 0,
    toolcall: {
      callId: `filler-${index}`,
      kind: 'execute',
      status: 'complete',
      title: `Filler ${index}`,
      meta: { command: 'echo filler', output: '' },
    },
  }));
  const fixture = (withFiller: boolean) => ({
    key: withFiller ? 'duplicate-call-virtual' : 'duplicate-call-short',
    exchanges: [
      { seq: 1, role: 'user', content: 'Start the long call', timestamp: '2026-10-01T00:00:00Z' },
      { seq: 2, role: 'agent', content: '', timestamp: '2026-10-01T00:00:01Z' },
      { seq: 3, role: 'user', content: 'Interrupt while it runs', timestamp: '2026-10-01T00:00:02Z' },
      { seq: 4, role: 'agent', content: '', timestamp: '2026-10-01T00:00:03Z' },
    ],
    exchange_aux: {
      2: [
        ...(withFiller ? filler : []),
        { seq: 2, line: 0, toolcall: { callId: 'dup-call', kind: 'execute', status: 'running', title: 'Duplicate call', meta: { command: 'echo dup' } } },
      ],
      4: [{ seq: 4, line: 0, toolcall: { callId: 'dup-call', kind: 'execute', status: 'complete', title: 'Duplicate call', meta: { command: 'echo dup' } } }],
    },
  });
  const duplicateButtons = () => [...document.querySelectorAll<HTMLElement>('button')]
    .filter((node) => node.textContent?.trim() === 'Duplicate call')
    .sort((left, right) => left.getBoundingClientRect().top - right.getBoundingClientRect().top);
  const originalError = console.error;
  const consoleErrors: string[] = [];
  console.error = (...args: unknown[]) => {
    consoleErrors.push(args.map((value) => String(value)).join(' '));
    originalError(...args);
  };
  try {
    (window as any).check.replaceSession(fixture(true));
    await settle(600);
    const el = scroller();
    el.scrollTop = el.scrollHeight;
    await settle(600);
    let buttons = duplicateButtons();
    assert(buttons.length === 2, `duplicated call should render two cards, got ${buttons.length}`);
    const [first, second] = buttons.map((node) => node.parentElement!.getBoundingClientRect());
    assert(
      first.bottom <= second.top + 2,
      `duplicated cards overlap (${Math.round(first.bottom)} > ${Math.round(second.top)})`,
    );
    const cards = buttons.map((node) => node.parentElement as HTMLElement);
    const before = cards.map((card) => Math.round(card.getBoundingClientRect().height));
    // Expand the first occurrence: its rows sit between the two cards, so a
    // shared virtualizer measurement (key collision) pushes the following row
    // over the expanded content instead of below it.
    buttons[0].click();
    await settle(700);
    const after = cards.map((card) => Math.round(card.getBoundingClientRect().height));
    assert(after[0] > before[0] + 100, `clicked duplicate card did not expand (${before[0]} -> ${after[0]})`);
    assert(
      Math.abs(after[1] - before[1]) <= 2,
      `expanding one duplicate expanded the other (${before[1]} -> ${after[1]})`,
    );
    const [expandedRect, collapsedRect] = cards.map((card) => card.getBoundingClientRect());
    assert(
      expandedRect.bottom <= collapsedRect.top + 2,
      `expanded card overlaps the next occurrence (${Math.round(expandedRect.bottom)} > ${Math.round(collapsedRect.top)})`,
    );
    assert(
      cards[0].innerText.includes('REMOTE DETAIL dup-call'),
      'expanded card should render its own loaded output',
    );
    assert(
      !cards[1].innerText.includes('REMOTE DETAIL dup-call'),
      'the expanded output leaked into the other occurrence of the call',
    );

    // The regular (non-virtualized) list keyed the cards the same way.
    (window as any).check.replaceSession(fixture(false));
    await settle(400);
    buttons = duplicateButtons();
    assert(buttons.length === 2, `short list should render two cards, got ${buttons.length}`);
    buttons[0].click();
    await settle(600);
    const shortCards = buttons.map((node) => node.parentElement as HTMLElement);
    const shortHeights = shortCards.map((card) => Math.round(card.getBoundingClientRect().height));
    assert(shortHeights[0] > shortHeights[1] + 100, 'expanding one card in the short list must not touch its duplicate');
    assert(
      shortCards[0].innerText.includes('REMOTE DETAIL dup-call') &&
        !shortCards[1].innerText.includes('REMOTE DETAIL dup-call'),
      'short list expanded details landed on the wrong card',
    );

    assert(
      !consoleErrors.some((message) => message.includes('same key')),
      `duplicate timeline keys rendered: ${consoleErrors.join(' | ')}`,
    );
    return {passed: true, cards: buttons.length, heights: after};
  } finally {
    console.error = originalError;
  }
}});

// A live turn keeps tool calls in transient role:"tool" exchanges. When the
// turn finishes, the viewer re-syncs the persisted session and the same call
// moves into its agent exchange's aux list. The timeline id is exchange-scoped,
// so that move changed the card's key and remounted it: the expansion cache was
// also keyed by the old id, so an expanded tool card collapsed the moment the
// reply completed. Expansion state must survive the live -> persisted re-key.
Object.assign(window, { runCompletionExpansionChecks: async () => {
  const settle = (ms = 300) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const contentText = 'EXPANDED DETAIL ' + 'detail line\n'.repeat(40);
  const thoughtText = 'EXPANDED THOUGHT ' + 'thought line\n'.repeat(40);
  const thoughtId = 'completion-expand-thought';
  const toolCall = {
    callId: 'completion-expand-tool',
    kind: 'read',
    status: 'running',
    title: 'Completion tool',
    meta: {},
    content: [{ type: 'text', text: contentText }],
  };
  const streaming = {
    key: 'completion-expand',
    exchanges: [
      { seq: 1, role: 'user', content: 'Start the call', timestamp: '2026-10-02T00:00:00Z' },
      { seq: 2, role: 'agent', content: 'Working on it', timestamp: '2026-10-02T00:00:01Z' },
      { role: 'thought', content: thoughtText, thought_id: thoughtId, timestamp: '2026-10-02T00:00:01Z' },
      { role: 'tool', content: '', timestamp: '2026-10-02T00:00:01Z', toolCall },
    ],
    exchange_aux: {},
  };
  const completed = {
    key: 'completion-expand',
    exchanges: [
      { seq: 1, role: 'user', content: 'Start the call', timestamp: '2026-10-02T00:00:00Z' },
      { seq: 2, role: 'agent', content: 'Working on it', timestamp: '2026-10-02T00:00:02Z' },
    ],
    exchange_aux: {
      2: [
        { seq: 2, line: 0, thought: thoughtText, thought_id: thoughtId },
        { seq: 2, line: 0, toolcall: { ...toolCall, status: 'complete' } },
      ],
    },
  };
  const toolButton = () => [...document.querySelectorAll('button')]
    .find((node) => (node.textContent || '').includes('Completion tool'));
  const thoughtButton = () => [...document.querySelectorAll('button')]
    .find((node) => /Thinking process|思考过程/.test(node.textContent || ''));
  const api = (window as any).check;
  api.replaceSession(streaming);
  await settle(500);
  const button = toolButton();
  assert(!!button, 'missing live tool card');
  const thinkingButton = thoughtButton();
  assert(!!thinkingButton, 'missing live thought block');
  thinkingButton!.click();
  button!.click();
  await settle(500);
  const card = button!.parentElement as HTMLElement;
  const expandedHeight = Math.round(card.getBoundingClientRect().height);
  assert(card.innerText.includes('EXPANDED DETAIL'), 'clicking should expand the live card');
  assert(expandedHeight > 150, `live card should show details (height ${expandedHeight})`);
  assert(document.body.innerText.includes('EXPANDED THOUGHT'), 'clicking should expand the live thought');

  api.replaceSession(completed);
  await settle(700);
  const completedButton = toolButton();
  assert(!!completedButton, 'missing completed tool card');
  const completedCard = completedButton!.parentElement as HTMLElement;
  const completedHeight = Math.round(completedCard.getBoundingClientRect().height);
  assert(
    completedCard.innerText.includes('EXPANDED DETAIL'),
    'an expanded tool card collapsed when the finished turn was re-synced',
  );
  assert(
    completedHeight > 150,
    `completed card lost its details (height ${completedHeight}, was ${expandedHeight})`,
  );
  assert(
    document.body.innerText.includes('EXPANDED THOUGHT'),
    'an expanded thought block collapsed when the finished turn was re-synced',
  );
  return { passed: true, expandedHeight, completedHeight };
}});

// Expanding a running execute tool call must refresh when the command finishes
// instead of locking an empty running snapshot into viewCache or dropping the
// completion update while an earlier slow/504 fetch is still in flight.
Object.assign(window, { runRunningExecuteCompletionChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const originalGetToolCall = sessionService.getToolCall;
  const api = (window as any).check;
  const buttonByText = (text: string) =>
    [...document.querySelectorAll<HTMLButtonElement>('button')]
      .find((node) => (node.textContent || '').includes(text));
  try {
    // 1. Running execute call (undefined meta, matching ACP) expanded before
    // completion: initial empty running fetch must not poison viewCache, and
    // completion must immediately fetch and display the final output.
    let phase1: 'running' | 'complete' = 'running';
    let phase1Calls = 0;
    sessionService.getToolCall = async (_root, _session, callId) => {
      phase1Calls += 1;
      if (phase1 === 'running') {
        return { callId, kind: 'execute', title: 'Run echo test', status: 'running', content: [] };
      }
      return {
        callId,
        kind: 'execute',
        title: 'Run echo test',
        status: 'complete',
        content: [{ type: 'text', text: 'FINAL CMD OUTPUT 1' }],
      };
    };
    const stamp = '2026-11-30T00:00:00Z';
    api.replaceSession({
      key: 'exec-live-complete',
      pending: true,
      exchanges: [
        { seq: 1, role: 'user', content: 'Run command', timestamp: stamp },
        {
          role: 'tool',
          content: '',
          timestamp: stamp,
          toolCall: { callId: 'exec-1', kind: 'execute', status: 'running', title: 'Run echo test' },
        },
      ],
      exchange_aux: {},
    });
    await settle(300);
    const btn1 = buttonByText('Run echo test');
    assert(!!btn1, 'missing running execute card');
    btn1!.click();
    await settle(300);
    assert(phase1Calls === 1, `expected initial fetch while running, got ${phase1Calls}`);

    phase1 = 'complete';
    api.replaceSession({
      key: 'exec-live-complete',
      pending: true,
      exchanges: [
        { seq: 1, role: 'user', content: 'Run command', timestamp: stamp },
        {
          role: 'tool',
          content: '',
          timestamp: stamp,
          toolCall: { callId: 'exec-1', kind: 'execute', status: 'complete', title: 'Run echo test', updateSeq: 1 },
        },
      ],
      exchange_aux: {},
    });
    await settle(300);
    const card1 = buttonByText('Run echo test')?.parentElement as HTMLElement;
    assert(card1?.innerText.includes('FINAL CMD OUTPUT 1'), `completed execute card missed output: ${card1?.innerText}`);

    // Turn completion re-sync moves the tool call into persisted exchange_aux.
    api.replaceSession({
      key: 'exec-live-complete',
      pending: false,
      exchanges: [
        { seq: 1, role: 'user', content: 'Run command', timestamp: stamp },
        { seq: 2, role: 'agent', content: 'Done.', timestamp: stamp },
      ],
      exchange_aux: {
        2: [{ seq: 2, line: 0, toolcall: { callId: 'exec-1', kind: 'execute', status: 'complete', title: 'Run echo test' } }],
      },
    });
    await settle(300);
    const persistedCard1 = buttonByText('Run echo test')?.parentElement as HTMLElement;
    assert(persistedCard1?.innerText.includes('FINAL CMD OUTPUT 1'), 'persisted execute card lost output after turn sync');

    // 2. Slow/hanging request (e.g. heading toward 504) while running must be
    // aborted and superseded immediately when completion arrives; and a 504 on
    // completion must recover when the user collapses and re-expands.
    let firstAborted = false;
    let callCount2 = 0;
    sessionService.getToolCall = async (_root, _session, callId, options) => {
      callCount2 += 1;
      if (callCount2 === 1) {
        return await new Promise((resolve) => {
          options?.signal?.addEventListener('abort', () => {
            firstAborted = true;
            resolve(null);
          });
        });
      }
      if (callCount2 === 2) {
        // Simulate 504 failure on the first completion attempt.
        return null;
      }
      return {
        callId,
        kind: 'execute',
        title: 'Run slow build',
        status: 'complete',
        content: [{ type: 'text', text: 'RECOVERED AFTER 504' }],
      };
    };
    api.replaceSession({
      key: 'exec-live-504',
      pending: true,
      exchanges: [
        { seq: 1, role: 'user', content: 'Run slow build', timestamp: stamp },
        {
          role: 'tool',
          content: '',
          timestamp: stamp,
          toolCall: { callId: 'exec-2', kind: 'execute', status: 'running', title: 'Run slow build', meta: { command: 'npm run build' } },
        },
      ],
      exchange_aux: {},
    });
    await settle(250);
    const btn2 = buttonByText('Run slow build');
    assert(!!btn2, 'missing slow execute card');
    btn2!.click();
    await settle(150);
    assert(callCount2 === 1, `expected slow initial request to start, got ${callCount2}`);

    api.replaceSession({
      key: 'exec-live-504',
      pending: true,
      exchanges: [
        { seq: 1, role: 'user', content: 'Run slow build', timestamp: stamp },
        {
          role: 'tool',
          content: '',
          timestamp: stamp,
          toolCall: { callId: 'exec-2', kind: 'execute', status: 'complete', title: 'Run slow build', meta: { command: 'npm run build' }, updateSeq: 1 },
        },
      ],
      exchange_aux: {},
    });
    await settle(300);
    assert(firstAborted, 'completion update should abort stale in-flight running fetch');
    assert(callCount2 === 2, `expected completion retry after abort, got ${callCount2}`);

    // Collapse and re-expand after the simulated 504 failure: must retry and show output.
    buttonByText('Run slow build')!.click();
    await settle(150);
    buttonByText('Run slow build')!.click();
    await settle(300);
    const card2 = buttonByText('Run slow build')?.parentElement as HTMLElement;
    assert(callCount2 === 3, `expected re-expand retry after 504, got ${callCount2}`);
    assert(card2?.innerText.includes('RECOVERED AFTER 504'), `re-expand did not recover output: ${card2?.innerText}`);

    return { passed: true, phase1Calls, firstAborted, callCount2 };
  } finally {
    sessionService.getToolCall = originalGetToolCall;
  }
}});

// A paused reader who expands a thought block while the reply streams must
// still be looking at it when the turn completes. The completion re-sync
// re-keys transient thought rows and drops the optimistic user copy, so the
// completion anchor resolves by content. Two ways that used to land the
// viewport screens above the reader:
//  - the first content match wins, and short repeated messages ("继续") exist
//    many turns earlier in the session;
//  - the live capture survives a return to the tail, so the next pause (the
//    expansion) pins the abandoned position.
// Both made the transcript jump back to a previous conversation as soon as
// the persisted exchanges and their stats replaced the live turn.
Object.assign(window, { runCompletionThoughtAnchorChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-13T00:00:00Z';
  const scroller = () => [...document.querySelectorAll('div')]
    .find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const lastUserRow = (root: HTMLElement) =>
    [...root.querySelectorAll<HTMLElement>('[data-user-message-index]')].pop();
  const thoughtButton = () => [...document.querySelectorAll<HTMLButtonElement>('button')]
    .find((node) => /Thinking process|思考过程/.test(node.textContent || ''));
  const history: any[] = [];
  for (let i = 0; i < 12; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: '继续', timestamp: stamp });
    history.push({
      seq: i * 2 + 2,
      role: 'agent',
      content: `回答 ${i}\n\n` + '这是一段用于把历史撑高的回复内容。\n'.repeat(8),
      timestamp: stamp,
    });
  }
  const latestUser = { seq: 25, role: 'user', content: '继续', timestamp: stamp };
  const thoughtText = 'THOUGHT ANCHOR ' + '思考内容\n'.repeat(30);
  // Tall enough that the latest user row can sit at the top of the viewport
  // while the streaming thought block below it stays reachable.
  const reply = '最后一条回复开始输出。\n\n' + '流式正文。\n\n'.repeat(14);
  const streamingFixture = (key: string) => ({
    key,
    pending: true,
    exchanges: [
      ...history,
      { role: 'user', content: '继续', timestamp: stamp },
      latestUser,
      { role: 'agent', content: reply, timestamp: stamp },
      { role: 'thought', content: thoughtText, thought_id: 'anchor-thought', timestamp: stamp },
    ],
    exchange_aux: {},
  });
  const completedFixture = (key: string) => ({
    key,
    exchanges: [
      ...history,
      latestUser,
      { seq: 26, role: 'agent', content: reply, timestamp: stamp },
    ],
    exchange_aux: {
      26: [{ seq: 26, line: 0, thought: thoughtText, thought_id: 'anchor-thought' }],
    },
  });
  const startStreaming = async (fixture: any) => {
    (window as any).check.replaceSession(fixture);
    (sessionService as any).dispatchDecrypted('session.stream', fixture.key, {
      root_id: 'test',
      event: { type: 'message_chunk', data: { content: 'x' } },
    }, {});
    await settle(600);
    const el = scroller();
    el.scrollTop = el.scrollHeight;
    await settle(300);
    return el;
  };
  const complete = async (fixture: any) => {
    (sessionService as any).dispatchDecrypted('session.done', fixture.key, { root_id: 'test' }, {});
    (window as any).check.replaceSession(fixture);
    await settle(700);
  };

  // (1) Content-prefix collisions: the anchor sits on the latest of many
  // identical "继续" messages. Completion must keep that row in place, not
  // resolve the first earlier duplicate.
  const keyA = 'completion-thought-duplicate';
  const elA = await startStreaming(streamingFixture(keyA));
  const elARect = elA.getBoundingClientRect();
  elA.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -5 }));
  const latestUserRow = lastUserRow(elA);
  assert(!!latestUserRow, 'missing latest user row');
  // Align the latest "继续" row with the top of the viewport. The tall reply
  // below it leaves the thought header on screen, so this is the row the
  // completion anchor must resolve.
  elA.scrollTop += latestUserRow!.getBoundingClientRect().top - elARect.top;
  await settle(350);
  const anchor = lastUserRow(elA);
  const anchorTop = anchor!.getBoundingClientRect().top;
  assert(
    Math.abs(anchorTop - elARect.top) < 40,
    `fixture did not place the latest user row at the top (${Math.round(anchorTop - elARect.top)}px)`,
  );
  const beforeTop = anchorTop;
  const thought = thoughtButton();
  assert(!!thought, 'missing streaming thought block');
  assert(
    thought!.getBoundingClientRect().top < elARect.bottom,
    `fixture hid the thought block below the fold (thought ${Math.round(thought!.getBoundingClientRect().top - elARect.top)}, viewport ${Math.round(elARect.height)}, user ${Math.round(anchorTop - elARect.top)})`,
  );
  thought!.click();
  await settle(300);
  const preScrollTop = elA.scrollTop;
  await complete(completedFixture(keyA));
  const afterAnchor = lastUserRow(elA);
  assert(!!afterAnchor, 'latest user row disappeared after completion');
  const anchorShift = afterAnchor!.getBoundingClientRect().top - beforeTop;
  assert(
    Math.abs(anchorShift) < 24,
    `completion anchored to an older duplicate (moved ${Math.round(anchorShift)}px, scrollTop ${Math.round(preScrollTop)} -> ${Math.round(elA.scrollTop)})`,
  );

  // (2) Stale live capture: read an earlier answer, return to the tail, then
  // pause by expanding the thought block. Completion must use the expansion
  // position, not the abandoned reading position.
  const keyB = 'completion-thought-stale';
  const elB = await startStreaming(streamingFixture(keyB));
  const elBRect = elB.getBoundingClientRect();
  elB.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -5 }));
  const oldRow = [...elB.querySelectorAll<HTMLElement>('[data-user-message-index]')][3];
  assert(!!oldRow, 'missing early history row');
  elB.scrollTop += oldRow.getBoundingClientRect().top - elBRect.top;
  await settle(400);
  elB.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: 100 }));
  elB.scrollTop = elB.scrollHeight;
  await settle(400);
  const thoughtBefore = thoughtButton();
  assert(!!thoughtBefore, 'missing streaming thought block');
  thoughtBefore!.click();
  await settle(250);
  const preStaleScrollTop = elB.scrollTop;
  await complete(completedFixture(keyB));
  assert(!!thoughtButton(), 'thought block disappeared after completion');
  // Pinning the abandoned reading position would land the transcript on that
  // old answer, far above the tail. A fresh capture keeps the viewport where
  // the expansion happened; only rows that actually changed above it shift.
  assert(
    elB.scrollTop >= preStaleScrollTop - 300,
    `completion reused a stale reading anchor (scrollTop ${Math.round(preStaleScrollTop)} -> ${Math.round(elB.scrollTop)})`,
  );
  return {
    passed: true,
    duplicateAnchorShift: Math.round(anchorShift),
    staleScrollShift: Math.round(elB.scrollTop - preStaleScrollTop),
  };
}});

// Completion hardening: the anchor must survive the parts of the re-sync that
// the basic fixture does not model.
//  - Tools move from a transient role:"tool" exchange into the agent's aux
//    list, so their exchange-scoped timeline id and index change. The callId
//    is the only stable identity; resolving by the old index pins a different
//    row and moves the reader.
//  - Rebuilding the row set makes the browser/scroller adjust scrollTop. Those
//    scroll events are layout corrections, not reading gestures; releasing the
//    hold on them leaves the transcript unguarded exactly when it settles.
//  - A big session's completion re-sync can land after the old 2s window.
//    The hold has to stay armed across it (bounded by the completion cap).
Object.assign(window, { runCompletionAnchorHardeningChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-13T00:00:00Z';
  const filler = '这是一段用于撑高历史记录的回复内容。\n'.repeat(10);
  const scroller = () => [...document.querySelectorAll('div')]
    .find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const toolTitle = 'ANCHOR TOOL TARGET';
  const toolRow = (root: HTMLElement) =>
    [...root.querySelectorAll<HTMLElement>('[data-timeline-index]')]
      .find((node) => (node.innerText || '').includes(toolTitle));
  const topOffset = (row: HTMLElement, el: HTMLElement) =>
    row.getBoundingClientRect().top - el.getBoundingClientRect().top;

  const history: any[] = [];
  for (let i = 0; i < 12; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `历史问题 ${i}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `历史回答 ${i}\n\n${filler}`, timestamp: stamp });
  }
  const toolCall = {
    callId: 'anchor-tool',
    kind: 'read',
    status: 'complete',
    title: toolTitle,
    meta: { filePath: 'anchor.ts', input: '{}' },
    content: [{ type: 'text', text: 'anchor tool detail\n'.repeat(8) }],
    locations: [{ path: 'anchor.ts' }],
  };
  const latestUser = { seq: 25, role: 'user', content: '继续', timestamp: stamp };
  const optimistic = { role: 'user', content: '继续', timestamp: stamp };
  const narration = { role: 'agent', content: `中间说明\n\n${filler}`, timestamp: stamp };
  // Tall enough that the anchor tool can sit at the top of the viewport with
  // the final answer still below it.
  const finalText = `最终回复\n\n${filler.repeat(6)}`;
  const live = (key: string, extra: any[] = []) => ({
    key,
    pending: true,
    exchanges: [
      ...history, ...extra, optimistic, latestUser,
      { role: 'tool', content: '', timestamp: stamp, toolCall },
      { role: 'agent', content: finalText, timestamp: stamp },
    ],
    exchange_aux: {},
  });
  const completed = (key: string, extra: any[] = []) => ({
    key,
    pending: false,
    exchanges: [
      ...history, ...extra, latestUser,
      { seq: 26, role: 'agent', content: finalText, timestamp: stamp },
    ],
    exchange_aux: { '26': [{ seq: 26, line: 0, toolcall: toolCall }] },
  });

  const armOnTool = async (fixture: any) => {
    (window as any).check.replaceSession(fixture);
    await settle(700);
    const el = scroller();
    const elRect = el.getBoundingClientRect();
    const row = toolRow(el);
    assert(!!row, `${fixture.key}: missing anchor tool row`);
    el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -5 }));
    el.scrollTop += row!.getBoundingClientRect().top - elRect.top;
    await settle(400);
    const anchored = toolRow(el);
    assert(!!anchored, `${fixture.key}: anchor tool row disappeared`);
    return { el, before: topOffset(anchored!, el), scrollTop: el.scrollTop };
  };

  // (1) callId beats the exchange-scoped index: completion removes the
  // optimistic user copy above the tool, so its index shifts by one.
  const keyA = 'completion-hardening-tool';
  const a = await armOnTool(live(keyA));
  (window as any).check.replaceSession(completed(keyA));
  await settle(900);
  const aRow = toolRow(a.el);
  assert(!!aRow, 'anchor tool row disappeared after completion');
  const aAfter = topOffset(aRow!, a.el);
  const toolShift = aAfter - a.before;
  assert(
    Math.abs(toolShift) < 8,
    `completion anchored the wrong row (tool moved ${Math.round(toolShift)}px, before ${Math.round(a.before)} after ${Math.round(aAfter)} scrollTop ${Math.round(a.scrollTop)} -> ${Math.round(a.el.scrollTop)}, index ${aRow!.dataset.timelineIndex})`,
  );

  // (2) In normal DOM flow with stable keys, completion does not run a rAF
  // scroll lock that fights the user: a subsequent scrollbar drag after
  // completion must be respected immediately without snapping back.
  const keyB = 'completion-hardening-user-scroll';
  const b = await armOnTool(live(keyB));
  (window as any).check.replaceSession(completed(keyB));
  await settle(150);
  const bRowBefore = toolRow(b.el);
  assert(!!bRowBefore, 'anchor tool row disappeared after completion');
  const targetUserScroll = scrollUpBy(b.el, 40);
  b.el.scrollTop = targetUserScroll;
  await settle(300);
  const nudgeShift = Math.round(b.el.scrollTop - targetUserScroll);
  assert(
    Math.abs(nudgeShift) < 4,
    `completion snapped back a user scroll (${targetUserScroll} -> ${Math.round(b.el.scrollTop)})`,
  );

  // (3) The re-sync lands after the old 2s settle window. Removing a tall
  // transient narration row above the tool moves it; the hold must stay armed
  // and pull it back.
  const keyC = 'completion-hardening-late';
  const c = await armOnTool(live(keyC, [narration]));
  (window as any).check.replaceSession(completed(keyC, [narration]));
  await settle(500);
  const cRowBefore = toolRow(c.el);
  assert(!!cRowBefore, 'anchor tool row disappeared after the first sync');
  const cBefore = topOffset(cRowBefore!, c.el);
  await settle(2200);
  (window as any).check.replaceSession(completed(keyC));
  await settle(700);
  const cRow = toolRow(c.el);
  assert(!!cRow, 'anchor tool row disappeared after the late sync');
  const lateShift = topOffset(cRow!, c.el) - cBefore;
  assert(
    Math.abs(lateShift) < 8,
    `a late completion sync moved the anchor (tool moved ${Math.round(lateShift)}px)`,
  );

  return {
    passed: true,
    toolShift: Math.round(toolShift),
    rebuildNudgeShift: Math.round(nudgeShift),
    lateSyncShift: Math.round(lateShift),
  };
}});

// On iOS the compositor applies a swipe before touchmove reaches the page, so
// the first pause this handler observes can already be at the reading
// position. The settle check used to see "no upward movement since the pause",
// treat the gesture as a stray tap and re-arm following — often only visible
// when the reply completed and the next update snapped the reader to the
// tail. The pause must be measured from where the finger landed.
Object.assign(window, { runPauseTimingChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-26T00:00:00Z';
  const line = '这是一段用于模拟 iOS 先滚动后派发 touchmove 的阅读内容。';
  const history: any[] = [];
  for (let i = 0; i < 14; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(5)}`, timestamp: stamp });
  }
  const user = { seq: 29, role: 'user', content: '请继续', timestamp: stamp };
  let content = line.repeat(6);
  const render = (pending: boolean) => (window as any).check.replaceSession({
    key: 'pause-timing',
    pending,
    exchanges: pending
      ? [...history, user, { role: 'agent', content, timestamp: stamp }]
      : [...history, user, { seq: 30, role: 'agent', content, timestamp: stamp }],
    exchange_aux: {},
  });
  render(true);
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const gap = () => Math.round(bottomGapOf(el));
  const jumpButton = () => document.querySelector('[data-mindfs-jump-latest="1"]') as HTMLElement | null;
  const fireTouch = (type: string, clientY: number) =>
    el.dispatchEvent(new TouchEvent(type, {
      bubbles: true,
      cancelable: true,
      touches: type === 'touchend' ? [] : [new Touch({ identifier: 1, target: el, clientY })],
    }));
  el.style.overflowAnchor = 'none';
  el.scrollTop = el.scrollHeight;
  await settle(300);
  el.scrollTop = el.scrollHeight;
  await settle(300);
  assert(gap() < 2, 'fixture should start at the tail');

  // The finger lands at the tail, then the compositor applies the swipe
  // before touchmove is delivered: the handler first sees the settled
  // position instead of the landing position.
  fireTouch('touchstart', 400);
  el.scrollTop = scrollUpBy(el, 420);
  fireTouch('touchmove', 420);
  await settle(120);
  fireTouch('touchend', 420);
  await settle(500);
  const readingGap = gap();
  assert(readingGap > 200, `pause measured from the applied scroll snapped back to the tail (${readingGap}px)`);
  assert(!!jumpButton(), 'a reading pause measured from the applied scroll left no jump button');

  // The turn completes and appends text. The paused reader must stay put.
  content += '\n\n' + line.repeat(8);
  render(false);
  await settle(400);
  assert(gap() > 200, `completion snapped the paused reader to the tail (${gap()}px)`);
  content += '\n\n' + line.repeat(4);
  render(false);
  await settle(350);
  assert(gap() > 200, `a later update dragged the paused reader down (${gap()}px)`);
  return { passed: true, readingGap, finalGap: gap() };
}});

// The completion re-sync replaces the live row set: transient narration rows
// below the reader disappear, the document shrinks, and the browser clamps
// scrollTop onto the new bottom. That clamp is not a return gesture. Holding
// the reading anchor across it must keep following off, so the reader's top
// row is restored when the rebuilt layout grows back instead of the next
// update pinning the tail.
Object.assign(window, { runCompletionClampChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-26T00:00:00Z';
  const line = '这是一段用于复现完成时行集重建导致滚动钳制的内容。';
  const history: any[] = [];
  for (let i = 0; i < 10; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(4)}`, timestamp: stamp });
  }
  const key = 'completion-clamp';
  const user = { seq: 21, role: 'user', content: '请继续', timestamp: stamp };
  const answer = `最终回复\n\n${line.repeat(3)}`;
  // A tall transient narration row sits below the reader while the turn is
  // live; the persisted exchange drops it. Paragraph breaks keep it tall at
  // both phone and desktop widths.
  const narrationBlock = `中间说明\n\n${line}\n\n`;
  const narration = { role: 'agent', content: narrationBlock.repeat(20), timestamp: stamp };
  const live = {
    key,
    pending: true,
    exchanges: [...history, user, { role: 'agent', content: answer, timestamp: stamp }, narration],
    exchange_aux: {},
  };
  const completed = () => ({
    key,
    pending: false,
    exchanges: [...history, user, { seq: 22, role: 'agent', content: answer, timestamp: stamp }],
    exchange_aux: {},
  });
  (window as any).check.replaceSession(live);
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const gap = () => Math.round(bottomGapOf(el));
  const answerRow = () =>
    [...el.querySelectorAll<HTMLElement>('[data-timeline-index]')]
      .find((node) => (node.innerText || '').includes('最终回复'));
  const topOffset = (row: HTMLElement) =>
    row.getBoundingClientRect().top - el.getBoundingClientRect().top;
  el.style.overflowAnchor = 'none';
  el.scrollTop = el.scrollHeight;
  await settle(300);
  el.scrollTop = el.scrollHeight;
  await settle(300);
  // Read from the start of the answer with the narration row below.
  const narrationRow = [...el.querySelectorAll<HTMLElement>('[data-timeline-index]')]
    .find((node) => (node.innerText || '').includes('中间说明'));
  assert(!!narrationRow && !!answerRow(), 'missing live narration or answer row');
  // Explicit reading pause (wheel up), then align the answer's start with the
  // top of the viewport and let the narration row sit below the fold.
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -5 }));
  el.scrollTop = clampRev(el, el.scrollTop + topOffset(answerRow()!) - 40);
  await settle(400);
  assert(gap() > 200, `fixture should be reading above the transient narration (${gap()}px)`);
  const beforeTop = topOffset(answerRow()!);

  (sessionService as any).dispatchDecrypted('session.done', key, { root_id: 'test' }, {});
  (window as any).check.replaceSession(completed());
  await settle(500);
  // The row set shrank below the reader; the browser may have clamped the
  // viewport onto the tail. Following must not re-arm from that. New content
  // then grows below; the anchor restores the reading row instead of the
  // next update pinning the tail.
  (window as any).check.replaceSession({
    ...completed(),
    exchanges: [
      ...completed().exchanges,
      { seq: 23, role: 'agent', content: `继续输出\n\n${line}\n\n`.repeat(20), timestamp: stamp },
    ],
  });
  await settle(600);
  const afterRow = answerRow();
  assert(!!afterRow, 'answer row disappeared after the completion rebuild');
  const afterGap = gap();
  assert(
    afterGap > 200,
    `a completion shrink-clamp re-armed following (${afterGap}px from the tail)`,
  );
  const afterTop = topOffset(afterRow!);
  assert(
    Math.abs(afterTop - beforeTop) < 24,
    `completion did not restore the reading row (${Math.round(beforeTop)} -> ${Math.round(afterTop)}px)`,
  );
  return { passed: true, afterGap, beforeTop: Math.round(beforeTop), afterTop: Math.round(afterTop) };
}});

// The transcript reserves tall tail space below the last row for the floating
// jump/task controls, so a reader can stop with the newest message fully
// visible while the scrollable bottom is still ~65-85px further down. Treating
// only the hard bottom as "at the tail" kept following paused there: new
// chunks landed below the fold and only the jump button could recover. A
// downward wheel/finger gesture that brings the content end into view must
// resume following. A reader who scrolled up and stopped in that reserved
// area without downward intent keeps their pause.
Object.assign(window, { runTailReturnChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-11T00:00:00Z';
  const line = '这是一段用于测试回到底部的中文内容，带 English words 和标点。';
  const history: any[] = [];
  for (let i = 0; i < 20; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(5)}`, timestamp: stamp });
  }
  const user = { seq: 41, role: 'user', content: '请继续', timestamp: stamp };
  const base = [...history, user];
  let content = line.repeat(6);
  const render = () => (window as any).check.replaceSession({
    key: 'tail-return',
    pending: true,
    exchanges: [...base, { role: 'agent', content, timestamp: stamp }],
    exchange_aux: {},
  });
  render();
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const gap = () => Math.round(bottomGapOf(el));
  const jumpButton = () => document.querySelector('[data-mindfs-jump-latest="1"]') as HTMLElement | null;
  const endMarker = () => document.querySelector('[data-session-scroll-end="1"]') as HTMLElement;
  const visibleTailTop = () => {
    const end = endMarker();
    assert(!!end, 'missing content end marker');
    return el.scrollTop + (end!.getBoundingClientRect().top - el.getBoundingClientRect().bottom);
  };
  const settleAtBottom = async () => {
    el.scrollTop = el.scrollHeight;
    await settle(300);
    el.scrollTop = el.scrollHeight;
    await settle(300);
  };
  const appendChunk = async () => {
    content += '\n\n' + line.repeat(2);
    render();
    dispatchStreamChunk('tail-return');
    await settle(250);
  };
  await settleAtBottom();
  assert(gap() < 2, 'fixture should start at the tail');

  // Read older messages; the pause surfaces the jump button.
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -5 }));
  el.scrollTop = scrollUpBy(el, 300);
  await settle(350);
  assert(!!jumpButton(), 'jump button should appear after scrolling up');
  assert(gap() > 200, 'fixture should be reading well above the tail');

  // Stop in the reserved tail area without any downward gesture: the reader
  // scrolled up, so the pause must hold.
  el.scrollTop = visibleTailTop();
  await settle(300);
  const readingGap = gap();
  assert(readingGap > 40, `reserved tail area should be below the 40px threshold (${readingGap}px)`);
  assert(!!jumpButton(), 'stopping in the tail area after scrolling up must keep the pause');
  await appendChunk();
  assert(gap() > 40, 'a paused reader in the reserved tail area must not be dragged down');

  // Return with a downward wheel and stop where the newest message is visible.
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: 100 }));
  el.scrollTop = clampRev(el, visibleTailTop() + 20);
  await settle(300);
  assert(!jumpButton(), 'a downward return to the visible tail must resume following');
  await appendChunk();
  assert(gap() < 2, `streamed output was not followed after returning to the tail (${gap()}px)`);
  return { passed: true, readingGap, finalGap: gap() };
}});

// A tap on a transcript control (tool card, ask_user option, link) carries a
// few pixels of finger drift on a phone. That drift paused tail-following even
// though the transcript never moved; when the reply appended more than the
// reserved tail area within the settle window, the pause check could no longer
// see the content end and latched following off until the jump button was
// clicked. A pause that never moved the reader up must always re-arm.
Object.assign(window, { runStrayTouchRecoveryChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-11T00:00:00Z';
  const line = '这是一段用于测试误触摸恢复的内容，带 English words 和标点。';
  const history: any[] = [];
  for (let i = 0; i < 20; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(5)}`, timestamp: stamp });
  }
  const user = { seq: 41, role: 'user', content: '请继续', timestamp: stamp };
  let content = line.repeat(6);
  const render = () => (window as any).check.replaceSession({
    key: 'stray-touch',
    pending: true,
    exchanges: [...history, user, { role: 'agent', content, timestamp: stamp }],
    exchange_aux: {},
  });
  render();
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const gap = () => Math.round(bottomGapOf(el));
  const jumpButton = () => document.querySelector('[data-mindfs-jump-latest="1"]') as HTMLElement | null;
  const fireTouch = (type: string, clientY: number) =>
    el.dispatchEvent(new TouchEvent(type, {
      bubbles: true,
      cancelable: true,
      touches: type === 'touchend' ? [] : [new Touch({ identifier: 1, target: el, clientY })],
    }));
  // Chromium's scroll anchoring silently follows the content end here, which
  // hides the latch; iOS Safari has no scroll anchoring, so a paused viewport
  // stays put while the reply grows below it.
  el.style.overflowAnchor = 'none';
  el.scrollTop = el.scrollHeight;
  await settle(300);
  el.scrollTop = el.scrollHeight;
  await settle(300);
  assert(gap() < 2, 'fixture should start at the tail');

  // Tap drift: the finger moves 3px down but the transcript never scrolls.
  fireTouch('touchstart', 300);
  fireTouch('touchmove', 303);
  fireTouch('touchend', 303);

  // The reply keeps streaming before the pause settle window closes. The new
  // rows push the content end more than the reserved tail area below the fold.
  content += '\n\n' + line.repeat(10);
  render();
  await settle(400);
  assert(gap() < 2, `a stray tap while streaming latched following off (${gap()}px below)`);
  assert(!jumpButton(), 'a stray tap while streaming surfaced the jump button');

  // Following keeps holding for later chunks.
  content += '\n\n' + line.repeat(4);
  render();
  await settle(300);
  assert(gap() < 2, `following did not hold after a stray tap (${gap()}px below)`);
  return { passed: true, finalGap: gap() };
}});

// An iOS fling back toward the tail keeps scrolling for longer than the
// 600ms wheel/touch intent window, and it usually decays inside the reserved
// tail padding, with the end marker just below the fold. The return gesture
// must re-arm following on position alone; waiting for a fresh intent event
// left the reader paused with the newest message on screen.
Object.assign(window, { runMomentumTailChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-11T00:00:00Z';
  const line = '这是一段用于测试惯性回到底部的内容，带 English words 和标点。';
  const history: any[] = [];
  for (let i = 0; i < 20; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(5)}`, timestamp: stamp });
  }
  let content = line.repeat(6);
  const render = () => (window as any).check.replaceSession({
    key: 'momentum-tail',
    exchanges: [...history, { seq: 41, role: 'user', content: '请继续', timestamp: stamp }, { role: 'agent', content, timestamp: stamp }],
    exchange_aux: {},
  });
  render();
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const gap = () => Math.round(bottomGapOf(el));
  const jumpButton = () => document.querySelector('[data-mindfs-jump-latest="1"]') as HTMLElement | null;
  const fireTouch = (type: string, clientY: number) =>
    el.dispatchEvent(new TouchEvent(type, {
      bubbles: true,
      cancelable: true,
      touches: type === 'touchend' ? [] : [new Touch({ identifier: 1, target: el, clientY })],
    }));
  el.scrollTop = el.scrollHeight;
  await settle(300);
  el.scrollTop = el.scrollHeight;
  await settle(300);
  assert(gap() < 2, 'fixture should start at the tail');

  // Read older messages.
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -100 }));
  el.scrollTop = scrollUpBy(el, 600);
  await settle(350);
  assert(!!jumpButton(), 'jump button should appear after scrolling up');

  // Fling back with the finger, then let momentum run past the intent window.
  // Five steps of 100px leave the view 100px above the hard bottom: inside
  // the reserved padding, with the end marker just below the fold.
  fireTouch('touchstart', 400);
  for (let step = 0; step < 5; step += 1) {
    fireTouch('touchmove', 400 - (step + 1) * 15);
    el.scrollTop = Math.min(el.scrollHeight, el.scrollTop + 100);
    await settle(50);
  }
  fireTouch('touchend', 345);
  await settle(700);
  const restingGap = gap();
  assert(restingGap > 40, `fling should rest inside the reserved tail area (${restingGap}px)`);
  assert(restingGap < 110, `fling should stop near the newest message (${restingGap}px)`);
  await settle(300);
  assert(!jumpButton(), 'a fling stopping near the newest message left the jump button up');

  // The next streamed chunk follows without another gesture.
  content += '\n\n' + line.repeat(4);
  render();
  dispatchStreamChunk('momentum-tail');
  await settle(300);
  assert(gap() < 2, `streamed output was not followed after the fling (${gap()}px)`);
  return { passed: true, restingGap, finalGap: gap() };
}});

// Re-arming following is a state change, not a scroll. On a virtualized
// transcript the reader's downward return mounts rows and corrects heights,
// and those range changes used to pin the hard bottom immediately — the
// viewport jumped out from under the gesture. The return must keep the
// position the reader stopped at; the next real content update still follows.
Object.assign(window, { runTailArmSilentChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-14T00:00:00Z';
  const line = '这是一段用于测试静默恢复跟随的中文内容，带 English words 和标点。';
  const history: any[] = [];
  for (let i = 0; i < 60; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(5)}`, timestamp: stamp });
  }
  let content = line.repeat(6);
  const render = () => (window as any).check.replaceSession({
    key: 'tail-arm-silent',
    exchanges: [
      ...history,
      { seq: 121, role: 'user', content: '请继续', timestamp: stamp },
      { role: 'agent', content, timestamp: stamp },
    ],
    exchange_aux: {},
  });
  render();
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const gap = () => Math.round(bottomGapOf(el));
  const jumpButton = () => document.querySelector('[data-mindfs-jump-latest="1"]') as HTMLElement | null;
  const endMarker = () => document.querySelector('[data-session-scroll-end="1"]') as HTMLElement;
  assert(!!el.querySelector('[data-timeline-index]'), 'fixture should mount timeline rows');
  el.scrollTop = el.scrollHeight;
  await settle(300);
  el.scrollTop = el.scrollHeight;
  await settle(300);
  assert(gap() < 2, 'fixture should start at the tail');

  // Read older messages.
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -100 }));
  el.scrollTop = scrollUpBy(el, 1200);
  await settle(350);
  assert(!!jumpButton(), 'jump button should appear after scrolling up');

  // Return down so the content end is visible while the hard bottom is not.
  const end = endMarker();
  assert(!!end, 'missing content end marker');
  const visibleTailTop =
    el.scrollTop +
    (end!.getBoundingClientRect().top - el.getBoundingClientRect().bottom);
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: 100 }));
  el.scrollTop = visibleTailTop + 16;
  await settle(300);
  assert(!jumpButton(), 'a downward return must re-arm following');
  const returnedGap = gap();
  assert(
    returnedGap > 40,
    `re-arming following jumped to the tail (${returnedGap}px below)`,
  );

  // The next chunk still follows.
  content += '\n\n' + line.repeat(4);
  render();
  dispatchStreamChunk('tail-arm-silent');
  await settle(300);
  assert(gap() < 2, `streamed output was not followed after the return (${gap()}px)`);
  return { passed: true, returnedGap, finalGap: gap() };
}});

// After a turn finishes, the App re-syncs the persisted exchanges. On iOS
// that re-sync can land well after the stream flag flips. A reader who slowly
// dragged back down to the visible tail (following re-armed inside the
// reserved padding, still above the hard bottom) must keep the position they
// stopped at: the re-sync rebuilds rows but is not new content, and pinning
// the tail dragged them past the reply they were reading.
Object.assign(window, { runLateSyncReaderChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-12-07T00:00:00Z';
  const line = '这是一段用于复现完成回复后慢慢下滑又被拉回底部的内容。';
  const build = () => {
    const exchanges: any[] = [];
    const exchange_aux: Record<string, any[]> = {};
    for (let i = 0; i < 45; i += 1) {
      exchanges.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
      exchanges.push({
        seq: i * 2 + 2,
        role: 'agent',
        content: `回答 ${i}\n\n${line.repeat(4)}`,
        timestamp: stamp,
        token_usage: { input_tokens: 100 + i, output_tokens: 50 + i },
      });
      exchange_aux[String(i * 2 + 2)] = [{
        seq: i * 2 + 2,
        line: 0,
        toolcall: {
          callId: `late-sync-tool-${i}`,
          kind: 'read',
          status: 'complete',
          title: `Tool ${i}`,
          meta: {},
          content: [{ type: 'text', text: `result ${i}\n${line.repeat(2)}` }],
        },
      }];
    }
    return { key: 'late-sync-reader', pending: false, exchanges, exchange_aux };
  };
  (window as any).check.replaceSession(build());
  await settle(800);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  assert(!!el.querySelector('[data-timeline-index]'), 'fixture should mount timeline rows');
  el.style.overflowAnchor = 'none';
  const gap = () => Math.round(bottomGapOf(el));
  const maxTop = () => Math.max(0, el.scrollHeight - el.clientHeight);
  const endMarker = () => document.querySelector('[data-session-scroll-end="1"]') as HTMLElement;
  const endBelow = () =>
    Math.round(endMarker().getBoundingClientRect().top - el.getBoundingClientRect().bottom);
  const jumpButton = () => document.querySelector('[data-mindfs-jump-latest="1"]');
  const fireTouch = (type: string, clientY: number) => el.dispatchEvent(new TouchEvent(type, {
    bubbles: true,
    cancelable: true,
    touches: type === 'touchend' ? [] : [new Touch({ identifier: 1, target: el, clientY })],
  }));
  const scrollToTail = async () => {
    el.scrollTop = el.scrollHeight;
    await settle(300);
    el.scrollTop = el.scrollHeight;
    await settle(300);
  };
  await scrollToTail();
  assert(gap() < 2, 'fixture should start at the tail');

  // Read older messages.
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -100 }));
  el.scrollTop = scrollUpBy(el, 700);
  await settle(350);
  assert(!!jumpButton(), 'jump button should appear after scrolling up');

  // Slowly drag back down, stopping with the finger still on the glass once
  // the content end is visible but the hard bottom is not.
  fireTouch('touchstart', 500);
  let steps = 0;
  while (endBelow() > -8 && steps < 120) {
    fireTouch('touchmove', 500 - (steps + 1) * 8);
    el.scrollTop = clampRev(el, el.scrollTop + 24);
    await settle(60);
    steps += 1;
  }
  await settle(200);
  assert(!jumpButton(), 'a downward return must re-arm following');
  const stoppedTop = el.scrollTop;
  const stoppedGap = gap();
  assert(
    stoppedGap > 40,
    `the return should stop inside the reserved tail area (${stoppedGap}px below)`,
  );

  // The completion re-sync rebuilds the same rows with new identities. It is
  // not new content; the reader's position must survive it, both while the
  // finger is down and after the release.
  (window as any).check.replaceSession(build());
  await settle(600);
  assert(
    Math.abs(el.scrollTop - stoppedTop) < 8,
    `a late completion re-sync moved the reader (${stoppedTop} -> ${el.scrollTop})`,
  );
  assert(gap() > 40, `a late completion re-sync pinned the tail (${gap()}px below)`);
  fireTouch('touchend', 500 - steps * 8);
  await settle(400);
  assert(
    Math.abs(el.scrollTop - stoppedTop) < 8,
    `the re-sync snapped the reader after the release (${stoppedTop} -> ${el.scrollTop})`,
  );

  // Actual streamed content still follows.
  const next = build();
  next.exchanges.push({
    seq: 999,
    role: 'agent',
    content: '追加内容\n\n' + line.repeat(4),
    timestamp: stamp,
  });
  (window as any).check.replaceSession(next);
  dispatchStreamChunk('late-sync-reader');
  await settle(400);
  assert(gap() < 2, `streamed content was not followed after the return (${gap()}px below)`);
  return { passed: true, stoppedGap, finalGap: gap() };
}});

// Editing a user message restarts the conversation from that point and
// streams a fresh reply. Unlike a normal send there is no optimistic
// pending_ack row to re-arm following, so the edit taps or the scroll used to
// reach the message left the iOS reader paused above the new reply. Submitting
// the inline editor must return the viewport to the tail.
Object.assign(window, { runEditResubmitChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-11T00:00:00Z';
  const line = '这是一段用于测试编辑重发的中文内容，带 English words 和标点。';
  const history: any[] = [];
  for (let i = 0; i < 6; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(5)}`, timestamp: stamp });
  }
  let reply = line.repeat(6);
  const render = (edited: boolean) => (window as any).check.replaceSession({
    key: 'edit-resubmit',
    type: 'chat',
    exchanges: [
      ...history,
      { seq: 13, role: 'user', content: edited ? '编辑后的第一条问题' : '请继续', timestamp: stamp },
      { role: 'agent', content: reply, timestamp: stamp },
    ],
    exchange_aux: {},
  });
  render(false);
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const gap = () => Math.round(bottomGapOf(el));
  const jumpButton = () => document.querySelector('[data-mindfs-jump-latest="1"]') as HTMLElement | null;
  el.scrollTop = el.scrollHeight;
  await settle(300);
  assert(gap() < 2, 'fixture should start at the tail');

  // Read up to the latest user message and open its inline editor.
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -100 }));
  el.scrollTop = scrollUpBy(el, 250);
  await settle(350);
  assert(gap() > 40, `fixture should be reading above the tail (${gap()}px)`);
  const row = el.querySelector<HTMLElement>('[data-session-seq="13"]');
  assert(!!row, 'missing latest user row');
  const editButton = [...row!.querySelectorAll('button')].find((node) =>
    /编辑消息|Edit message/.test(node.getAttribute('aria-label') || ''),
  );
  assert(!!editButton, 'missing inline edit button');
  editButton!.click();
  await settle(150);
  const textarea = row!.querySelector('textarea');
  assert(!!textarea, 'missing inline editor');
  const valueSetter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!;
  valueSetter.call(textarea, '编辑后的第一条问题');
  textarea!.dispatchEvent(new Event('input', { bubbles: true }));
  await settle(50);
  const sendButton = [...row!.querySelectorAll('button')].find((node) =>
    /^(发送|Send)$/.test((node.textContent || '').trim()),
  );
  assert(!!sendButton, 'missing edit submit button');
  sendButton!.click();
  await settle(400);

  // The regenerated reply streams at the tail.
  reply = line.repeat(10);
  render(true);
  await settle(400);
  assert(gap() < 2, `editing and resending did not follow the reply (${gap()}px)`);
  assert(!jumpButton(), 'editing and resending left the jump button up');
  return { passed: true, finalGap: gap() };
}});

// Expanding a card is a deliberate pause. When the expanded rows later merge
// or collapse, the content shrinks and the browser clamps the viewport back to
// the hard bottom, which hides the jump button. The pause must end there too:
// keeping it made following silently off even though the button was gone, and
// later streamed output was not followed.
Object.assign(window, { runExpansionRecoveryChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-11T00:00:00Z';
  const line = '这是一段用于测试展开后恢复跟随的中文内容，带 English words 和标点。';
  const history: any[] = [];
  for (let i = 0; i < 8; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(4)}`, timestamp: stamp });
  }
  const toolSeq = 18;
  const user = { seq: 17, role: 'user', content: '最后的问题\n' + line.repeat(2), timestamp: stamp };
  const render = (withTool: boolean, reply: string) => (window as any).check.replaceSession({
    key: 'expansion-recovery',
    exchanges: [...history, user, { seq: toolSeq, role: 'agent', content: reply, timestamp: stamp }],
    exchange_aux: withTool
      ? {
          [String(toolSeq)]: [{
            seq: toolSeq,
            line: 0,
            toolcall: {
              callId: 'merge-tool',
              kind: 'read',
              status: 'complete',
              title: 'Mergeable tool',
              meta: {},
            },
          }],
        }
      : {},
  });
  render(true, line.repeat(4));
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  // Chromium's scroll anchoring follows the growing card by itself, which
  // hides the pause; iOS Safari has no scroll anchoring, so the viewport
  // stays put and the jump button surfaces.
  el.style.overflowAnchor = 'none';
  const gap = () => Math.round(bottomGapOf(el));
  const jumpButton = () => document.querySelector('[data-mindfs-jump-latest="1"]') as HTMLElement | null;
  el.scrollTop = el.scrollHeight;
  await settle(300);
  el.scrollTop = el.scrollHeight;
  await settle(300);
  assert(gap() < 2, 'fixture should start at the tail');

  // Expand the last tool call: the details grow below the viewport and the
  // deliberate pause surfaces the jump button.
  const toolButton = [...document.querySelectorAll('button')].find((node) =>
    (node.textContent || '').includes('Mergeable tool'),
  ) as HTMLElement | undefined;
  assert(!!toolButton, 'missing tool card');
  toolButton!.click();
  await settle(700);
  assert(gap() > 40, `expanding should push the tail below the fold (${gap()}px)`);
  assert(!!jumpButton(), 'expanding should surface the jump button');

  // Merging/collapsing the call shrinks the content back under the viewport.
  // No scroll event is produced (scrollTop stays where it was), so the content
  // observer must end the intentional pause. The jump button hides at the same
  // time; keeping the pause would make it invisible and later output would not
  // be followed.
  toolButton!.click();
  await settle(500);
  assert(gap() < 2, `collapsing should return to the hard bottom (${gap()}px)`);
  assert(!jumpButton(), 'collapsing should hide the jump button');
  render(false, line.repeat(10));
  await settle(400);
  assert(gap() < 2, `output after a collapsed expansion was not followed (${gap()}px)`);
  return { passed: true, finalGap: gap() };
}});

// Expanding a card is a deliberate pause, including while the reply streams.
// A short tool detail keeps the pause inside the reserved tail area, and the
// streamed growth there used to end the pause on the next content resize or
// scroll event: every new chunk re-armed tail-following and snapped the
// viewport back down. A slow upward drag inside the zone was pulled down chunk
// by chunk (a fast drag escaped before the next chunk landed). Only a layout
// shrink that brings the tail back into view may end the pause on its own.
Object.assign(window, { runExpandedStreamScrollChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-13T00:00:00Z';
  const line = '这是一段用于测试流式生成时展开工具卡后向上滚动的中文内容，带 English words 和标点。';
  const history: any[] = [];
  for (let i = 0; i < 8; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(4)}`, timestamp: stamp });
  }
  let reply = '正在生成回复。\n\n' + line.repeat(3);
  const key = 'expanded-stream-scroll';
  // The expanded details stay short on purpose (a few locations, no body):
  // the pause must keep working even when the card ends up inside the reserved
  // tail padding, where the tail-slop rules used to re-arm following to the
  // still-growing reply.
  const toolCall = {
    callId: 'stream-expand-tool',
    kind: 'read',
    status: 'running',
    title: 'Streaming tool',
    meta: {},
    content: [{ type: 'text', text: '' }],
    locations: [{ path: 'src/app.ts', line: 12 }],
  };
  const render = () => (window as any).check.replaceSession({
    key,
    pending: true,
    exchanges: [
      ...history,
      { seq: 17, role: 'user', content: '最后的问题', timestamp: stamp },
      { seq: 18, role: 'agent', content: reply, timestamp: stamp },
      { role: 'tool', content: '', timestamp: stamp, toolCall },
    ],
    exchange_aux: {},
  });
  render();
  await settle(700);
  (sessionService as any).dispatchDecrypted('session.stream', key, {
    root_id: 'test',
    event: { type: 'message_chunk', data: { content: 'x' } },
  }, {});
  await settle(200);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  // iOS Safari has no scroll anchoring; disable Chromium's so growth moves the
  // reader exactly like the reported PWA behavior.
  el.style.overflowAnchor = 'none';
  const gap = () => Math.round(bottomGapOf(el));
  const scrollToTail = async () => {
    el.scrollTop = el.scrollHeight;
    await settle(300);
    el.scrollTop = el.scrollHeight;
    await settle(300);
  };
  const chunk = async () => {
    reply += '\n\n' + '新增片段';
    render();
    await settle(220);
  };
  const fireTouch = (type: string, clientY: number) => el.dispatchEvent(new TouchEvent(type, {
    bubbles: true,
    cancelable: true,
    touches: type === 'touchend' ? [] : [new Touch({ identifier: 1, target: el, clientY })],
  }));
  await scrollToTail();
  assert(gap() < 2, `fixture should start at the tail (${gap()}px below)`);

  const toolButton = [...document.querySelectorAll('button')].find((node) =>
    (node.textContent || '').includes('Streaming tool'),
  ) as HTMLElement | undefined;
  assert(!!toolButton, 'missing streaming tool card');
  toolButton!.click();
  await settle(400);
  const pauseTop = el.scrollTop;
  const expandedGap = gap();
  assert(expandedGap > 8 && expandedGap < 140, `fixture should pause inside the tail area (${expandedGap}px below)`);

  // Streamed growth alone must not re-arm following and snap to the bottom.
  await chunk();
  await chunk();
  assert(el.scrollTop <= pauseTop + 2, `streamed growth dragged the paused reader down (${pauseTop} -> ${el.scrollTop})`);
  assert(gap() > 40, `streamed growth snapped the paused reader to the bottom (${gap()}px below)`);

  // A slow upward drag with chunks landing between steps must make progress.
  const dragStart = el.scrollTop;
  fireTouch('touchstart', 420);
  for (let step = 1; step <= 8; step += 1) {
    fireTouch('touchmove', 420 + step * 5);
    el.scrollTop = scrollUpBy(el, 5);
    await settle(40);
    if (step % 2 === 0) {
      await chunk();
    }
    assert(el.scrollTop <= dragStart + 2, `chunk ${step} pulled the dragging reader back down (${dragStart} -> ${el.scrollTop})`);
  }
  fireTouch('touchend', 460);
  await settle(300);
  assert(el.scrollTop <= pauseTop + 2, `slow upward scrolling was dragged back down (${pauseTop} -> ${el.scrollTop})`);

  // Returning to the tail still resumes following.
  await scrollToTail();
  await chunk();
  assert(gap() < 2, `returning to the tail did not resume following (${gap()}px below)`);
  return { passed: true, expandedGap, pauseTop, finalGap: gap() };
}});

// Scrolling inside a nested transcript scroller (expanded tool result, code
// block, diagram) is not a transcript reading gesture. The scroll-event
// handler already ignores those events, but the wheel/touch intent handlers
// paused tail-following anyway, so the next streamed chunk landed off screen
// until the jump button was clicked.
Object.assign(window, { runNestedScrollerChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-11T00:00:00Z';
  const line = '这是一段用于测试嵌套滚动区域的中文内容，带 English words 和标点。';
  const history: any[] = [];
  for (let i = 0; i < 20; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(5)}`, timestamp: stamp });
  }
  const user = { seq: 41, role: 'user', content: '请继续', timestamp: stamp };
  const base = [...history, user];
  let content = line.repeat(6);
  const render = () => (window as any).check.replaceSession({
    key: 'nested-scroller',
    pending: true,
    exchanges: [...base, { role: 'agent', content, timestamp: stamp }],
    exchange_aux: {},
  });
  render();
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const gap = () => Math.round(bottomGapOf(el));
  const jumpButton = () => document.querySelector('[data-mindfs-jump-latest="1"]') as HTMLElement | null;
  const appendChunk = async () => {
    content += '\n\n' + line.repeat(2);
    render();
    await settle(250);
  };
  const scrollToTail = async () => {
    el.scrollTop = el.scrollHeight;
    await settle(300);
    el.scrollTop = el.scrollHeight;
    await settle(300);
  };
  const fireTouch = (node: EventTarget, type: string, clientY: number) =>
    node.dispatchEvent(new TouchEvent(type, {
      bubbles: true,
      cancelable: true,
      touches: type === 'touchend' ? [] : [new Touch({ identifier: 1, target: node as EventTarget, clientY })],
    }));
  await scrollToTail();
  assert(gap() < 2, 'fixture should start at the tail');

  // Inject a tall vertical scroller inside the last message row.
  const row = [...el.querySelectorAll('[data-session-seq]')].pop() as HTMLElement;
  assert(!!row, 'missing last transcript row');
  const nested = document.createElement('div');
  nested.setAttribute('data-nested-scroller', '1');
  nested.style.cssText = 'height:120px;overflow-y:auto;border:1px solid transparent';
  nested.innerHTML = '<div style="height:600px">nested content</div>';
  row.appendChild(nested);
  await settle(350);
  await scrollToTail();
  nested.scrollTop = 200;

  // Wheel inside the nested scroller must not pause the transcript.
  nested.dispatchEvent(new WheelEvent('wheel', { bubbles: true, cancelable: true, deltaY: -50 }));
  await settle(120);
  nested.scrollTop = 200;
  await appendChunk();
  assert(gap() < 2, `wheel inside a nested scroller paused following (${gap()}px below)`);
  assert(!jumpButton(), 'wheel inside a nested scroller surfaced the jump button');

  // Same for a finger drag inside the nested scroller.
  fireTouch(nested, 'touchstart', 300);
  fireTouch(nested, 'touchmove', 340);
  fireTouch(nested, 'touchend', 340);
  await appendChunk();
  assert(gap() < 2, `touch drag inside a nested scroller paused following (${gap()}px below)`);

  // A wheel on the transcript itself is still a reading gesture.
  nested.remove();
  await settle(150);
  el.scrollTop = el.scrollHeight;
  await settle(200);
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -50 }));
  el.scrollTop = scrollUpBy(el, 250);
  await settle(300);
  await appendChunk();
  assert(gap() > 40, 'scrolling the transcript should still pause following');
  const jump = jumpButton();
  assert(!!jump, 'pausing following should surface the jump button');
  jump!.click();
  await settle(200);
  await appendChunk();
  assert(gap() < 2, 'the jump button should resume following');
  return { passed: true, finalGap: gap() };
}});

// The composer growing (multi-line draft) and the iOS keyboard both resize
// the transcript without changing its content. While the reader follows the
// tail, the scroll position must stay pinned instead of leaving the newest
// lines hidden below the new viewport until the next streamed chunk.
Object.assign(window, { runScrollerResizeChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-11-11T00:00:00Z';
  const line = '这是一段用于测试容器尺寸变化的中文内容，带 English words 和标点。';
  const exchanges: any[] = [];
  for (let i = 0; i < 20; i += 1) {
    exchanges.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    exchanges.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(5)}`, timestamp: stamp });
  }
  (window as any).check.replaceSession({ key: 'scroller-resize', exchanges, exchange_aux: {} });
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  const shell = document.querySelector('#root > div') as HTMLElement;
  assert(!!shell, 'missing harness shell');
  const gap = () => Math.round(bottomGapOf(el));
  const check = async (height: string, label: string) => {
    shell.style.height = height;
    await settle(350);
    assert(gap() < 2, `${label}: tail was not re-anchored (${gap()}px below)`);
  };
  assert(!!el.querySelector('[data-timeline-index]'), 'resize check should mount timeline rows');
  el.scrollTop = el.scrollHeight;
  await settle(300);
  el.scrollTop = el.scrollHeight;
  await settle(300);
  assert(gap() < 2, 'fixture should start at the tail');
  await check('55vh', 'transcript shrunk');
  await check('100vh', 'transcript grown');
  await check('60vh', 'transcript shrunk again');
  shell.style.height = '100vh';
  await settle(250);
  return { passed: true, finalGap: gap() };
}});

// Long markdown tokens without spaces (inline code identifiers, URLs) used to
// run past the message column and get clipped at the phone's right edge.
// They must wrap in place, while fenced code blocks keep their own horizontal
// scroller.
Object.assign(window, { runMarkdownOverflowChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const content = [
    '如果想让子会话显示 token,最小改动是：在',
    '',
    '`handleTaskProgressMessage`/`handleTaskNotification`',
    '把 `msg.Usage` 塞进 `ToolCall.Meta`,并在',
    '`attachBackgroundSessionUpdates.finish()` 里用',
    '`WithExchangeTokenUsage` 持久化——claude 路径可行；ACP 路径没有数据源，做不了。',
    '',
    'https://example.com/' + 'segment/'.repeat(40),
    '',
    '```ts',
    'const veryLongIdentifier = "' + 'x'.repeat(260) + '";',
    '```',
  ].join('\n');
  (window as any).check.replaceSession({
    key: 'markdown-overflow',
    exchanges: [{ seq: 1, role: 'agent', content, timestamp: '2026-11-12T00:00:00Z' }],
    exchange_aux: {},
  });
  await settle(400);
  const viewer = document.querySelector('[data-session-seq="1"] .markdown-viewer') as HTMLElement | null;
  assert(!!viewer, 'missing markdown viewer');
  let scroller: HTMLElement | null = null;
  for (let node = viewer.parentElement; node; node = node.parentElement) {
    if (getComputedStyle(node).overflowY === 'auto') { scroller = node; break; }
  }
  assert(!!scroller, 'missing transcript scroller');
  const limit = scroller.getBoundingClientRect().right;
  const offenders = [...viewer.querySelectorAll('p, p code, p a')]
    .filter((node) => node.getBoundingClientRect().right > limit + 0.5)
    .map((node) => `${node.tagName.toLowerCase()}: ${(node.textContent || '').slice(0, 32)}`);
  const overflowX = Math.round(scroller.scrollWidth - scroller.clientWidth);
  const pre = viewer.querySelector('pre') as HTMLElement | null;
  assert(!!pre, 'missing fenced code block');
  return {
    passed: offenders.length === 0 && overflowX <= 1,
    overflowX,
    offenders,
    codeBlockScrolls: pre.scrollWidth > pre.clientWidth,
  };
}});

// A streaming turn increments streamVersion; when the turn completes,
// sessionPending flips true -> false. Resetting streamVersion to 0 on that
// flip used to make SessionViewer treat the completion rebuild as new streamed
// content and yank a reader who had returned to the visible tail (above the
// hard bottom) down to the hard bottom.
Object.assign(window, { runStreamingCompletionTailHoldChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-12-16T00:00:00Z';
  const line = '这是一段用于测试流式结束后不误判新内容拉底的文本。';
  const key = 'stream-completion-tail-hold';
  const build = (pending: boolean, extra = '') => {
    const exchanges: any[] = [];
    const exchange_aux: Record<string, any[]> = {};
    for (let i = 0; i < 45; i += 1) {
      exchanges.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
      exchanges.push({
        seq: i * 2 + 2,
        role: 'agent',
        content: `回答 ${i}\n\n${line.repeat(4)}${i === 44 ? extra : ''}`,
        timestamp: stamp,
      });
      exchange_aux[String(i * 2 + 2)] = [{
        seq: i * 2 + 2,
        line: 0,
        toolcall: {
          callId: `stream-hold-tool-${i}`,
          kind: 'read',
          status: 'complete',
          title: `Tool ${i}`,
          meta: {},
          content: [{ type: 'text', text: `result ${i}` }],
        },
      }];
    }
    return { key, pending, exchanges, exchange_aux };
  };
  (window as any).check.replaceSession(build(true));
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  assert(!!el.querySelector('[data-timeline-index]'), 'fixture should mount timeline rows');
  el.style.overflowAnchor = 'none';
  const gap = () => Math.round(bottomGapOf(el));
  const maxTop = () => Math.max(0, el.scrollHeight - el.clientHeight);
  const endMarker = () => document.querySelector('[data-session-scroll-end="1"]') as HTMLElement;
  const endBelow = () =>
    Math.round(endMarker().getBoundingClientRect().top - el.getBoundingClientRect().bottom);
  const fireTouch = (type: string, clientY: number) => el.dispatchEvent(new TouchEvent(type, {
    bubbles: true,
    cancelable: true,
    touches: type === 'touchend' ? [] : [new Touch({ identifier: 1, target: el, clientY })],
  }));

  el.scrollTop = el.scrollHeight;
  await settle(300);
  // Stream multiple chunks so streamVersion > 0 while sessionPending is true.
  for (let i = 0; i < 3; i += 1) {
    (window as any).check.replaceSession(build(true, `\n\n流式块 ${i}：${line}`));
    dispatchStreamChunk(key, `流式块 ${i}`);
    await settle(80);
  }
  await settle(250);
  assert(gap() < 2, `fixture should follow stream at the tail (${gap()}px)`);

  // Pause well above the tail, then slowly return to the visible tail inside
  // the reserved padding (above the hard bottom).
  fireTouch('touchstart', 300);
  el.scrollTop = scrollUpBy(el, 420);
  fireTouch('touchmove', 360);
  fireTouch('touchend', 360);
  await settle(300);
  assert(gap() > 250, `fixture should be paused above tail (${gap()}px)`);

  fireTouch('touchstart', 440);
  const targetTop = -55;
  let y = 440;
  for (let step = 1; step <= 6; step += 1) {
    y -= 20;
    fireTouch('touchmove', y);
    el.scrollTop = Math.round(el.scrollTop + ((targetTop - el.scrollTop) * step) / 6);
    await settle(40);
  }
  fireTouch('touchend', y);
  await settle(350);
  assert(endBelow() <= 8, `end marker should be visible at stopped position (${endBelow()}px)`);
  const stoppedGap = gap();
  assert(stoppedGap > 35, `return should have stopped above hard bottom (${stoppedGap}px)`);

  // Complete the turn (session.done + pending: true -> false + persisted rebuild).
  (sessionService as any).dispatchDecrypted('session.done', key, { root_id: 'test' }, {});
  (window as any).check.replaceSession(build(false, `\n\n流式块 2：${line}`));
  await settle(500);
  const afterDoneGap = gap();
  assert(
    Math.abs(afterDoneGap - stoppedGap) < 12,
    `turn completion snapped a tail-armed reader (${stoppedGap}px -> ${afterDoneGap}px)`,
  );

  // Next real streamed chunk in a new turn must still follow to the bottom.
  (window as any).check.replaceSession(build(true, `\n\n新一轮输出：${line.repeat(4)}`));
  dispatchStreamChunk(key, '新一轮输出');
  await settle(400);
  const finalGap = gap();
  assert(finalGap < 2, `new streamed content was not followed (${finalGap}px)`);
  return { passed: true, stoppedGap, afterDoneGap, finalGap };
}});

// iOS 120Hz ProMotion slow drags move <2px per touchmove, and holding a finger
// still while streaming exceeds the 150ms settle timer. Neither may yank the
// viewport back to the tail, and a -2px thumb-lift jitter after scrolling up
// must not look like a return-to-tail gesture.
Object.assign(window, { runSlowTouchAndHoldChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-12-16T00:00:00Z';
  const line = '这是一段用于测试 120Hz 慢滑与长按不跳底的中文内容。';
  const key = 'slow-touch-hold';
  const history: any[] = [];
  for (let i = 0; i < 20; i += 1) {
    history.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    history.push({ seq: i * 2 + 2, role: 'agent', content: `回答 ${i}\n\n${line.repeat(5)}`, timestamp: stamp });
  }
  let content = line.repeat(6);
  const render = () => (window as any).check.replaceSession({
    key,
    pending: true,
    exchanges: [...history, { seq: 41, role: 'user', content: '继续', timestamp: stamp }, { role: 'agent', content, timestamp: stamp }],
    exchange_aux: {},
  });
  render();
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  el.style.overflowAnchor = 'none';
  const gap = () => Math.round(bottomGapOf(el));
  const fireTouch = (type: string, clientY: number) => el.dispatchEvent(new TouchEvent(type, {
    bubbles: true,
    cancelable: true,
    touches: type === 'touchend' ? [] : [new Touch({ identifier: 1, target: el, clientY })],
  }));
  const scrollToTail = async () => {
    el.scrollTop = el.scrollHeight;
    await settle(300);
    el.scrollTop = el.scrollHeight;
    await settle(300);
  };
  await scrollToTail();
  assert(gap() < 2, `fixture should start at bottom (${gap()}px)`);

  // 1) Active finger hold for >250ms while streaming: settle timer must NOT
  // yank scrollTop to the bottom while the finger is still down.
  const firstRowBeforeHold = [...el.querySelectorAll<HTMLElement>('[data-timeline-index]')].find((n) => n.getBoundingClientRect().bottom > el.getBoundingClientRect().top + 4)!;
  const holdAnchorKey = firstRowBeforeHold.dataset.anchorKey!;
  const holdAnchorTop = firstRowBeforeHold.getBoundingClientRect().top;
  fireTouch('touchstart', 300);
  fireTouch('touchmove', 303);
  content += '\n\n' + line.repeat(12);
  render();
  dispatchStreamChunk(key, line);
  await settle(300);
  const gapDuringHold = gap();
  assert(gapDuringHold > 80, `settle timer yanked viewport while finger was still down (${gapDuringHold}px)`);
  const holdAfterNode = [...el.querySelectorAll<HTMLElement>('[data-anchor-key]')].find((n) => n.dataset.anchorKey === holdAnchorKey)!;
  assert(Math.abs(holdAfterNode.getBoundingClientRect().top - holdAnchorTop) <= 6, `visible content moved while finger held (${holdAnchorTop} -> ${holdAfterNode.getBoundingClientRect().top})`);
  fireTouch('touchend', 303);
  await settle(350);

  // 2) 120Hz slow upward drag (1px per touchmove inside the reserved tail area)
  // must pause following instead of being swallowed by the 2px per-frame gate.
  await scrollToTail();
  fireTouch('touchstart', 300);
  let y = 300;
  for (let i = 0; i < 45; i += 1) {
    y += 1;
    fireTouch('touchmove', y);
    el.scrollTop = scrollUpBy(el, 1);
  }
  // 3) Thumb-lift -2px jitter without any downward scroll must NOT resume following.
  fireTouch('touchmove', y - 2);
  fireTouch('touchend', y - 2);
  await settle(300);
  const slowDragGap = gap();
  assert(slowDragGap >= 35, `slow 120Hz drag should remain paused (${slowDragGap}px)`);
  content += '\n\n' + line.repeat(10);
  render();
  dispatchStreamChunk(key, line);
  await settle(300);
  const afterChunkGap = gap();
  assert(afterChunkGap > 150, `slow drag or lift jitter got snapped to bottom (${afterChunkGap}px)`);
  return { passed: true, gapDuringHold, slowDragGap, afterChunkGap };
}});

// Switching from a paused short session to a long virtualized session must land
// at the new session's bottom without inheriting the old session's row heights
// or scroll offset. Sending a pending_ack message while paused must pin to the
// bottom even if another timeline update arrives before the next animation frame.
Object.assign(window, { runSendWhilePausedAndSwitchChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-12-16T00:00:00Z';
  const line = '这是一段用于测试短长会话切换和暂停态发送滚底的中文内容。';

  // Start in a short (non-virtualized, 85-row) session and pause in the middle.
  const shortExchanges: any[] = [];
  for (let i = 0; i < 42; i += 1) {
    shortExchanges.push({ seq: i * 2 + 1, role: 'user', content: `短会话问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    shortExchanges.push({ seq: i * 2 + 2, role: 'agent', content: `短会话回答 ${i}\n\n${line.repeat(4)}`, timestamp: stamp });
  }
  (window as any).check.replaceSession({ key: 'short-switch-src', pending: false, exchanges: shortExchanges, exchange_aux: {} });
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  assert(!!el.querySelector('[data-timeline-index]'), 'source session should mount timeline rows');
  el.style.overflowAnchor = 'none';
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -100 }));
  el.scrollTop = clampRev(el, -Math.round(maxScrollOf(el) * 0.7));
  await settle(350);
  const gap = () => Math.round(bottomGapOf(el));
  assert(gap() > 400, `short session should be paused in middle (${gap()}px)`);

  // Switch to a long virtualized session: must land at the bottom, not at the
  // old short session's scrollTop.
  const longExchanges: any[] = [];
  for (let i = 0; i < 65; i += 1) {
    longExchanges.push({ seq: i * 2 + 1, role: 'user', content: `长会话问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
    longExchanges.push({ seq: i * 2 + 2, role: 'agent', content: `长会话回答 ${i}\n\n${line.repeat(5)}`, timestamp: stamp });
  }
  (window as any).check.replaceSession({ key: 'long-switch-dst', pending: false, exchanges: longExchanges, exchange_aux: {} });
  await settle(800);
  assert(!!el.querySelector('[data-mindfs-load-earlier="1"]'), 'destination long session should be windowed');
  const switchGap = gap();
  assert(switchGap < 4, `switching from paused short session to long session did not land at bottom (${switchGap}px)`);

  // Pause well above the bottom in the long session, then send a pending_ack
  // user message followed immediately (same tick) by an ack update.
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -120 }));
  el.scrollTop = scrollUpBy(el, 1600);
  await settle(350);
  assert(gap() > 1000, `long session should be paused above tail (${gap()}px)`);

  const optimistic = { role: 'user', content: '刚发送的新消息', timestamp: stamp, pending_ack: true };
  (window as any).check.replaceSession({
    key: 'long-switch-dst',
    pending: true,
    exchanges: [...longExchanges, optimistic],
    exchange_aux: {},
  });
  // Immediate follow-up timeline update before rAF (simulates quick server ack).
  await settle(5);
  (window as any).check.replaceSession({
    key: 'long-switch-dst',
    pending: true,
    exchanges: [...longExchanges, { seq: 131, role: 'user', content: '刚发送的新消息', timestamp: stamp }],
    exchange_aux: {},
  });
  await settle(450);
  const sendGap = gap();
  assert(sendGap < 4, `sending a message while paused did not scroll to bottom (${sendGap}px)`);
  return { passed: true, switchGap, sendGap };
}});

// Completion / replay anchor hardening:
// 1) When transient rows above a paused assistant_text row collapse on re-sync,
//    exchange indices shift so the old assistant:${idx}:0 id now belongs to a
//    different reply. The anchor must verify contentHint and stay on the
//    original reply instead of jumping to the shifted one.
// 2) If a turn completes while the user is actively flinging (scroll movement
//    within the settle window), the anchor must not lock onto a mid-fling row
//    and fight the fling.
Object.assign(window, { runAnchorShiftAndFlingChecks: async () => {
  const settle = (ms = 250) => new Promise((resolve) => setTimeout(resolve, ms));
  const assert = (condition: boolean, message: string) => { if (!condition) throw new Error(message); };
  const stamp = '2026-12-16T00:00:00Z';
  const line = '这是一段用于测试索引平移锚点校验与惯性滑行完成不锁死的中文内容。';
  const key = 'anchor-shift-fling';

  const makeHistory = (withTransient: boolean) => {
    const exchanges: any[] = [];
    for (let i = 0; i < 55; i += 1) {
      exchanges.push({ seq: i * 2 + 1, role: 'user', content: `问题 ${i}\n${line.repeat(2)}`, timestamp: stamp });
      if (withTransient && i === 25) {
        exchanges.push({ role: 'thought', content: `临时思考 ${line.repeat(4)}`, thought_id: 'transient-thought-25', timestamp: stamp });
      }
      exchanges.push({ seq: i * 2 + 2, role: 'agent', content: `唯一标识回答-${i}\n\n${line.repeat(5)}`, timestamp: stamp });
    }
    return exchanges;
  };

  (window as any).check.replaceSession({ key, pending: true, exchanges: makeHistory(true), exchange_aux: {} });
  await settle(700);
  const el = [...document.querySelectorAll('div')].find((node) => getComputedStyle(node).overflowY === 'auto') as HTMLElement;
  assert(!!el.querySelector('[data-timeline-index]'), 'fixture should mount timeline rows');
  el.style.overflowAnchor = 'none';
  el.scrollTop = el.scrollHeight;
  await settle(300);

  // Scroll up to reply 35 (which sits after the transient thought at i=25).
  el.dispatchEvent(new WheelEvent('wheel', { bubbles: true, deltaY: -120 }));
  el.scrollTop = clampRev(el, -Math.round(maxScrollOf(el) * 0.38));
  await settle(400);
  const findVisibleReply = () => {
    const top = el.getBoundingClientRect().top;
    const rows = [...el.querySelectorAll<HTMLElement>('[data-timeline-index]')];
    for (const row of rows) {
      const rect = row.getBoundingClientRect();
      if (rect.bottom > top + 8 && rect.top < top + 200) {
        const match = (row.innerText || '').match(/唯一标识回答-(\d+)/);
        if (match) return { id: match[0], top: rect.top - top };
      }
    }
    return null;
  };
  const before = findVisibleReply();
  assert(!!before, 'missing visible assistant reply before re-sync');

  // Foreground replay (pending stays false, or completion drops transient row)
  // shifts exchange indices so the old assistant:${idx}:0 id now belongs to the
  // next reply. The reader must stay on the same reply.
  (sessionService as any).dispatchDecrypted('session.done', key, { root_id: 'test' }, {});
  (window as any).check.replaceSession({ key, pending: false, exchanges: makeHistory(false), exchange_aux: {} });
  await settle(500);
  const afterRow = [...el.querySelectorAll<HTMLElement>('[data-timeline-index]')]
    .find((node) => (node.innerText || '').includes(before!.id));
  assert(!!afterRow, `anchored reply ${before!.id} disappeared after index shift`);
  const shiftPx = Math.round(
    (afterRow!.getBoundingClientRect().top - el.getBoundingClientRect().top) - before!.top,
  );
  assert(Math.abs(shiftPx) < 24, `index-shifted assistant id anchored to wrong reply (${shiftPx}px)`);

  // Now simulate a new turn finishing right in the middle of an active fling:
  // scroll events keep moving upward during completion; the anchor must NOT
  // lock and snap scrollTop backward.
  (window as any).check.replaceSession({ key, pending: true, exchanges: makeHistory(false), exchange_aux: {} });
  await settle(300);
  const startFlingTop = el.scrollTop;
  el.scrollTop = Math.max(0, startFlingTop - 120);
  await settle(30);
  (sessionService as any).dispatchDecrypted('session.done', key, { root_id: 'test' }, {});
  (window as any).check.replaceSession({ key, pending: false, exchanges: makeHistory(false), exchange_aux: {} });
  for (let step = 1; step <= 4; step += 1) {
    await settle(30);
    el.scrollTop = scrollUpBy(el, 100);
  }
  const flingEndTop = el.scrollTop;
  await settle(250);
  const flingDrift = Math.round(el.scrollTop - flingEndTop);
  assert(
    Math.abs(flingDrift) < 24,
    `completion during active fling snapped scrollTop back (${flingEndTop} -> ${el.scrollTop})`,
  );
  return { passed: true, shiftPx, flingDrift };
}});
