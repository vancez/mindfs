import assert from "node:assert/strict";
import { test } from "node:test";
import {
  DESKTOP,
  IPHONE_USER_AGENT,
  MOBILE,
  registerSessionViewerChecks,
} from "./sessionViewerHarness.mjs";

// Browser regressions for SessionViewer, run against the fixture in
// tests/session-virtualization.tsx at phone and desktop widths.
//
//   node --test tests/session-viewer.e2e.test.mjs
//
// Target a single behavior with --test-name-pattern, for example:
//
//   node --test tests/session-viewer.e2e.test.mjs --test-name-pattern="fling"
//
// The fixture is not a production build entry point and needs no live agent.

registerSessionViewerChecks([
  // --- Tail following -------------------------------------------------------
  // The transcript reserves tall tail space below the last row for the
  // floating controls, so the newest message can be fully visible above the
  // scrollable bottom. Returning there with a downward wheel/finger gesture
  // must resume following; stopping there after scrolling up keeps the pause.
  {
    run: "runTailReturnChecks",
    label: "a downward return to the visible tail resumes following",
  },
  // A tap's 2-3px finger drift is not a reading pause. When streamed growth
  // pushed the content end out of view inside the settle window, following
  // used to latch off until the jump button was clicked. Chromium's scroll
  // anchoring hides this; the check disables it to match iOS Safari.
  {
    run: "runStrayTouchRecoveryChecks",
    label: "tap drift while streaming keeps following",
  },
  // An iOS fling keeps scrolling longer than the 600ms intent window and
  // usually decays inside the reserved tail padding, with the end marker just
  // below the fold. The return gesture must re-arm following on position.
  {
    run: "runMomentumTailChecks",
    label: "a fling back to the newest message resumes following",
  },
  // Re-arming following is a state change, not a scroll. On a virtualized
  // transcript the return gesture mounts rows and corrects heights; those
  // range changes must not pin the hard bottom by themselves, or the viewport
  // jumps out from under the gesture. The next chunk still follows.
  {
    run: "runTailArmSilentChecks",
    label: "a downward return to the tail re-arms without jumping",
  },
  // The completion re-sync can land after the reply finished. A reader who
  // slowly dragged back to the visible tail, stopping inside the reserved
  // padding, must keep the position they stopped at through that rebuild; a
  // rebuild is not new content. The next real streamed chunk still follows.
  {
    run: "runLateSyncReaderChecks",
    label: "a late completion re-sync keeps a reader who returned to the tail",
    verify: (result) => {
      assert.ok(
        result.stoppedGap > 40,
        `the return should have stopped above the hard bottom (${result.stoppedGap}px)`,
      );
      assert.ok(result.finalGap < 2, `streamed content was not followed (${result.finalGap}px)`);
    },
  },
  // Completing a real streamed turn (sessionPending true -> false) must not
  // reset streamVersion in a way that looks like new streamed content and
  // snaps a reader who returned to the visible tail down to the hard bottom.
  {
    run: "runStreamingCompletionTailHoldChecks",
    label: "completing a streamed turn keeps a reader who returned to the visible tail",
    verify: (result) => {
      assert.ok(result.stoppedGap > 35, `should stop above hard bottom (${result.stoppedGap}px)`);
      assert.ok(
        Math.abs(result.afterDoneGap - result.stoppedGap) < 12,
        `completion snapped tail-armed reader (${result.stoppedGap}px -> ${result.afterDoneGap}px)`,
      );
      assert.ok(result.finalGap < 2, `next streamed turn was not followed (${result.finalGap}px)`);
    },
  },
  // An active finger hold past the 150ms settle timer must not yank to bottom,
  // 120Hz slow drags (<2px per frame) must pause following, and a -2px thumb
  // lift jitter without downward scroll must not re-arm following.
  {
    run: "runSlowTouchAndHoldChecks",
    label: "active touch hold, 120Hz slow drag, and thumb-lift jitter stay stable",
    viewports: [
      { ...MOBILE, hasTouch: true, userAgent: IPHONE_USER_AGENT },
    ],
    verify: (result) => {
      assert.ok(result.gapDuringHold > 80, `active hold yanked to bottom (${result.gapDuringHold}px)`);
      assert.ok(result.afterChunkGap > 150, `slow drag/jitter got snapped (${result.afterChunkGap}px)`);
    },
  },
  // Switching from a paused short session to a long virtualized session must
  // start at the bottom without inheriting old heights/offset, and sending a
  // message while paused must reach the bottom even if an ack lands immediately.
  {
    run: "runSendWhilePausedAndSwitchChecks",
    label: "switching short-to-long sessions and sending while paused both pin to bottom",
    verify: (result) => {
      assert.ok(result.switchGap < 4, `session switch left gap ${result.switchGap}px`);
      assert.ok(result.sendGap < 4, `send while paused left gap ${result.sendGap}px`);
    },
  },
  // Shifting exchange indices on completion must not anchor assistant_text to
  // a different reply via its index-scoped id, and completing mid-fling must
  // not lock the viewport against the reader's momentum.
  {
    run: "runAnchorShiftAndFlingChecks",
    label: "index-shifted assistant anchor stays put and mid-fling completion does not snap",
    verify: (result) => {
      assert.ok(Math.abs(result.shiftPx) < 24, `shifted anchor moved by ${result.shiftPx}px`);
      assert.ok(Math.abs(result.flingDrift) < 24, `mid-fling completion snapped by ${result.flingDrift}px`);
    },
  },
  // Editing a message regenerates the conversation from that point. There is
  // no optimistic pending_ack row to re-arm following, so submitting the
  // inline editor must return the viewport to the tail itself.
  {
    run: "runEditResubmitChecks",
    label: "editing and resending follows the regenerated reply",
  },
  // Expanding a tool card pauses following on purpose. If the card later
  // merges/collapses, the shrink returns the viewport to the hard bottom and
  // hides the jump button; following must be armed again with it.
  {
    run: "runExpansionRecoveryChecks",
    label: "collapsing an expanded card re-arms following at the tail",
  },
  // Expanding a card while the reply streams is a reading pause that must
  // survive the streamed growth right below it. The card is still inside the
  // reserved tail area, where streamed growth used to re-arm following and
  // snap a slow upward drag back down chunk by chunk.
  {
    run: "runExpandedStreamScrollChecks",
    label: "expanding during a stream keeps a slow upward drag",
    verify: (result) => {
      assert.ok(
        result.expandedGap > 8,
        `expanded pause left the tail slop (${result.expandedGap}px)`,
      );
      assert.ok(
        result.finalGap < 2,
        `returning to the tail stopped following (${result.finalGap}px)`,
      );
    },
  },
  // Scrolling an expanded tool result, diagram, or code block is not a
  // transcript reading gesture.
  {
    run: "runNestedScrollerChecks",
    label: "nested scroller gestures do not pause following",
  },
  // A growing composer or the iOS keyboard resizes the transcript without
  // content changes; a following reader must stay pinned to the tail.
  {
    run: "runScrollerResizeChecks",
    label: "resizing the transcript keeps the tail pinned",
  },
  // A streamed append must not drag a reader who paused inside the 8px tail
  // slop back to the bottom; returning to the tail still resumes following.
  {
    run: "runStreamingAppendChecks",
    label: "a paused reader survives a streamed append",
    verify: (result) => assert.deepEqual(result.inputs, ["wheel", "touch"]),
  },
  // Streamed text growth during a paused reader's top-edge rubber-band bounce
  // must not change scrollHeight mid-bounce: the delta is absorbed into the
  // tail padding while bouncing and restored with a matching scrollTop shift
  // once the bounce returns into range.
  {
    run: "runTopBounceAbsorbChecks",
    label: "top-edge bounce absorbs streamed growth and restores the tail padding",
  },
  // A streamed append must not re-center the quick user-message popup while
  // the reader is scrolling through it.
  {
    run: "runSummaryPopupChecks",
    label: "the user-summary popup survives a streamed append",
  },
  // Markdown highlighting, images, diagrams, code blocks and late chunks grow
  // the content after its timeline render. A short first conversation has no
  // virtualizer scroll-body event to re-anchor the tail, so growth while
  // following must pin the tail and growth while paused must surface the jump
  // button without waiting for a scroll event.
  {
    run: "runContentGrowthChecks",
    label: "late content growth keeps the tail followed",
  },
  // A turn finishing re-syncs the persisted exchanges, which can drop or
  // re-key transient rows above the viewport. A paused reader's top visible
  // row must keep its screen offset, and the anchor must yield to a scroll.
  {
    run: "runCompletionAnchorChecks",
    label: "completion keeps the paused reader's anchor",
    verify: (result) => {
      assert.ok(
        Math.abs(result.anchorShift) < 6,
        `completion moved the reading anchor by ${result.anchorShift}px`,
      );
      assert.ok(result.userScrollKept > 0, "user scroll was not preserved");
    },
  },
  // Pausing by expanding a thought block and completing the turn must keep
  // the expanded block on screen. The anchor must resolve repeated short
  // content to the nearest occurrence (not the first earlier one), and must
  // not reuse a capture from a pause the reader already returned from.
  {
    run: "runCompletionThoughtAnchorChecks",
    label: "completion after expanding a thought keeps the reading position",
    verify: (result) => {
      assert.ok(
        Math.abs(result.duplicateAnchorShift) < 24,
        `completion anchored to an older duplicate (${result.duplicateAnchorShift}px)`,
      );
      assert.ok(
        result.staleScrollShift > -300,
        `completion reused a stale reading anchor (${result.staleScrollShift}px)`,
      );
    },
  },
  // Completion hardening: ensure the anchor resolves tools by callId across
  // the live -> persisted re-key, respects user scrollbar movement immediately
  // after completion without a fighting rAF lock, and stays anchored across a
  // late re-sync (>2s later).
  {
    run: "runCompletionAnchorHardeningChecks",
    label: "completion keeps the anchor through re-keys, user scrolls and late syncs",
    verify: (result) => {
      assert.ok(
        Math.abs(result.toolShift) < 8,
        `completion pinned a different row after the tool re-key (${result.toolShift}px)`,
      );
      assert.ok(
        Math.abs(result.rebuildNudgeShift) < 4,
        `completion snapped back a user scroll (${result.rebuildNudgeShift}px)`,
      );
      assert.ok(
        Math.abs(result.lateSyncShift) < 8,
        `a late completion sync moved the reading anchor (${result.lateSyncShift}px)`,
      );
    },
  },
  // iOS applies a swipe before touchmove reaches the page, so the first
  // observed pause position can already be the reading position. The settle
  // check must measure from where the finger landed instead of treating the
  // gesture as a stray tap and re-arming following.
  {
    run: "runPauseTimingChecks",
    label: "a reading pause survives iOS scrolled-before-touchmove timing",
    verify: (result) => {
      assert.ok(
        result.readingGap > 200,
        `pause settle snapped back to the tail (${result.readingGap}px)`,
      );
      assert.ok(
        result.finalGap > 200,
        `completion dragged the paused reader down (${result.finalGap}px)`,
      );
    },
  },
  // The completion re-sync can drop tall transient rows below a paused
  // reader, and the browser clamps scrollTop onto the shrunken bottom. That
  // clamp is a layout correction: it must not re-arm following or the next
  // update pins the reader to the tail.
  {
    run: "runCompletionClampChecks",
    label: "a completion shrink-clamp does not re-arm a paused reader",
    verify: (result) => {
      assert.ok(
        result.afterGap > 200,
        `the shrink-clamp re-armed following (${result.afterGap}px from the tail)`,
      );
      assert.ok(
        Math.abs(result.afterTop - result.beforeTop) < 24,
        `completion did not restore the reading row (${result.beforeTop} -> ${result.afterTop}px)`,
      );
    },
  },

  // --- Tail layout ----------------------------------------------------------
  // The floating user-message-summary control must stay below the last
  // transcript row at the tail instead of covering the reply's right edge.
  {
    run: "runTailClearanceChecks",
    label: "the transcript tail clears the summary control",
    waitFor: ['[data-mindfs-user-summary="1"]', "[data-session-seq]"],
    verify: (result) =>
      assert.ok(result.clearance >= 0, `expected no overlap, got ${result.clearance}px`),
  },

  // --- Turn-windowed long sessions -----------------------------------------
  // Thought-heavy long sessions mount only a bounded tail window in normal DOM
  // flow, and loading earlier batches must preserve the anchored screen row.
  {
    run: "runTimelineEstimateChecks",
    label: "long sessions mount a bounded window and load earlier without jumping",
    verify: (result) => {
      assert.ok(
        result.initialRows > 0 && result.initialRows <= 120,
        `expected bounded initial window, got ${result.initialRows} rows`,
      );
      assert.ok(
        Math.abs(result.prependShift) <= 4,
        `load earlier shifted viewport by ${result.prependShift}px`,
      );
    },
  },
  // Dragging upward through long text replies on mobile PWA must have zero
  // height-estimate drift under the finger and zero post-touch jump.
  {
    run: "runTextEstimateChecks",
    label: "long text rows drag smoothly without drift or post-touch jump",
    viewports: [
      { ...MOBILE, hasTouch: true, userAgent: IPHONE_USER_AGENT },
      { ...DESKTOP, hasTouch: true },
    ],
    verify: (result) => {
      assert.ok(
        Math.abs(result.fingerDrag) < 20,
        `content slid ${result.fingerDrag}px under an upward drag`,
      );
      assert.ok(
        Math.abs(result.flushed) < 20,
        `post-touch scroll jumped ${result.flushed}px after the touch`,
      );
    },
  },

  // --- Tool cards and timeline identity ------------------------------------
  // An expanded card must keep its loaded remote details while the same call
  // receives streamed updates; blanking them on every meta/content identity
  // change made the transcript bounce near the tail.
  {
    run: "runExpandedToolUpdateChecks",
    label: "an expanded tool card survives streamed updates",
    verify: (result) => {
      assert.ok(result.expandedHeight > 200, `expected an expanded card, got ${result.expandedHeight}px`);
      assert.ok(result.reversals < 2, `transcript oscillated (${result.reversals} reversals)`);
    },
  },
  // On completion the transient role:"tool"/role:"thought" exchanges move into
  // the agent exchange's aux list. Timeline ids are exchange-scoped, so the
  // remount used to lose the expansion cache and close the card.
  {
    run: "runCompletionExpansionChecks",
    label: "an expanded tool card survives the turn completion re-sync",
    verify: (result) => {
      assert.ok(result.expandedHeight > 150, `expected an expanded card, got ${result.expandedHeight}px`);
      assert.ok(result.completedHeight > 150, `completed card collapsed to ${result.completedHeight}px`);
    },
  },
  // Expanding a running execute tool call must refresh when the command
  // finishes instead of caching an empty running snapshot or staying stuck
  // behind an earlier slow/504 fetch.
  {
    run: "runRunningExecuteCompletionChecks",
    label: "an expanded running execute card shows output on completion and recovers from 504",
    verify: (result) => {
      assert.ok(result.firstAborted, "stale in-flight running fetch should be aborted on completion");
      assert.equal(result.callCount2, 3, "re-expanding after 504 should retry fetching details");
      assert.equal(result.userShellFetchCount, 0, "running userShell card should not fetch remote details");
      assert.ok(result.apiReadyAttempts >= 2, `expected api_not_ready retry after apiReady, got ${result.apiReadyAttempts}`);
    },
  },
  // A call interrupted while running and completed in the next turn is
  // recorded twice with the same server callId. Both occurrences need their
  // own timeline identity or React keys and the virtualizer cache collide.
  {
    run: "runDuplicateCallIdChecks",
    label: "a tool call recorded in two exchanges renders two independent cards",
    verify: (result) =>
      assert.equal(result.cards, 2, "expected both recorded occurrences to render"),
  },

  // --- Markdown layout ------------------------------------------------------
  // Inline code identifiers and URLs have no spaces to wrap at, so they used
  // to extend past the message column and get clipped at the phone's right
  // edge. The transcript must not scroll horizontally, but fenced code blocks
  // must keep their own scroller.
  {
    run: "runMarkdownOverflowChecks",
    label: "long markdown tokens stay inside the transcript width",
    viewports: [
      { ...MOBILE, hasTouch: true, userAgent: IPHONE_USER_AGENT },
      { ...DESKTOP, hasTouch: true },
    ],
    verify: (result) =>
      assert.ok(result.codeBlockScrolls, "long code block lines should scroll inside their own block"),
  },
  // A long uploaded file token (such as a screen recording filename) in a
  // user bubble is an unbreakable inline pill; at phone width it used to spill
  // past the bubble's right edge and clip at the viewport. It must truncate
  // with an ellipsis inside the bubble instead.
  {
    run: "runUserFileTokenOverflowChecks",
    label: "long file tokens stay inside the user message bubble",
    viewports: [
      { ...MOBILE, hasTouch: true, userAgent: IPHONE_USER_AGENT },
      { ...DESKTOP, hasTouch: true },
    ],
    verify: (result) => {
      assert.ok(result.overflow <= 0.5, `file token spills ${result.overflow}px past the user bubble`);
      assert.ok(result.overflowX <= 1, `transcript scrolls horizontally by ${result.overflowX}px`);
    },
  },
  // Expanding or collapsing a tall ThinkingBlock in column-reverse must
  // reconcile scrollTop synchronously before paint rather than waiting for rAF,
  // preventing a 1-frame upward jump and snap-back flash.
  {
    run: "runThoughtExpandFlashChecks",
    label: "expanding and collapsing a thought block keeps its position without a pre-paint flash",
    verify: (result) => {
      assert.ok(
        Math.abs(result.expandImmediateShift) <= 2 && Math.abs(result.expandSettledShift) <= 2,
        `expanding thought block jumped (${result.expandImmediateShift}px immediate, ${result.expandSettledShift}px settled)`,
      );
      assert.ok(
        Math.abs(result.collapseImmediateShift) <= 2 && Math.abs(result.collapseSettledShift) <= 2,
        `collapsing thought block jumped (${result.collapseImmediateShift}px immediate, ${result.collapseSettledShift}px settled)`,
      );
    },
  },
  // Expanding and collapsing edit/tool cards across varying line counts (and
  // capped 60vh cards on mobile) as well as thinking blocks must snap body
  // heights to integer pixels and never shift sibling rows or drift on toggle.
  {
    run: "runToolCardSubpixelToggleChecks",
    label: "expanding and collapsing edit and thought cards stays sub-pixel stable",
    verify: (result) => {
      assert.ok(
        result.maxBodyFrac <= 0.05,
        `expanded card body had fractional height (${result.maxBodyFrac}px)`,
      );
      assert.ok(
        result.maxExpandShift <= 0.15 && result.maxCollapseShift <= 0.15,
        `card toggle shifted rows (expand=${result.maxExpandShift}px, collapse=${result.maxCollapseShift}px)`,
      );
    },
  },
  // Collapsing a tall card while paused near the top of the transcript
  // shrinks the column-reverse scroll range, so the browser clamps scrollTop
  // before the card's layout effect reconciles. That clamp is a layout
  // consequence, not a reader scroll; it used to be folded into the anchor's
  // target offset and jumped the page down by the card height.
  {
    run: "runTopAnchorCollapseChecks",
    label: "collapsing a tall card near the top keeps the reading anchor in place",
    verify: (result) => {
      assert.ok(
        Math.abs(result.expandAnchorShift) <= 2 &&
          Math.abs(result.collapseAnchorShift) <= 2 &&
          Math.abs(result.reExpandAnchorShift) <= 2,
        `card toggle near the top scrolled the anchor (expand=${result.expandAnchorShift}px, collapse=${result.collapseAnchorShift}px, re-expand=${result.reExpandAnchorShift}px)`,
      );
    },
  },
  // Long sessions must not auto-load earlier history while idle; earlier rows
  // load only when approaching the top edge, and touch-triggered prepends must
  // keep scrollTop untouched and visible text sub-pixel phase stable.
  {
    run: "runOnDemandPrependPhaseChecks",
    label: "long session skips idle history preload and loads smoothly near top edge",
    verify: (result) => {
      assert.equal(result.idleRows, result.initialRows, `idle session preloaded (${result.initialRows} -> ${result.idleRows})`);
      assert.equal(result.midRows, result.initialRows, `mid-transcript preloaded (${result.initialRows} -> ${result.midRows})`);
      assert.ok(result.afterEdgeRows > result.initialRows, `expected edge load (${result.initialRows} -> ${result.afterEdgeRows})`);
      assert.equal(result.scrollTopWrites, 0, `touch top prepend wrote scrollTop ${result.scrollTopWrites} times`);
      assert.ok(
        result.maxPhaseShift <= 0.05 && result.maxScreenShift <= 0.05,
        `touch top prepend shifted visible text (phase=${result.maxPhaseShift}px, screen=${result.maxScreenShift}px)`,
      );
    },
  },
  // While scrolled up reading history during active execution, newly streamed
  // blocks appended at the bottom must never push the paused viewport upward,
  // even when they arrive right after scrolling or in rapid bursts.
  {
    run: "runStreamingPausedPushChecks",
    label: "newly streamed blocks never push a paused reader upward",
    verify: (result) => {
      assert.ok(
        result.maxDrift <= 4 && result.finalDrift <= 4,
        `streamed blocks pushed paused reader upward (maxDrift=${result.maxDrift}px, finalDrift=${result.finalDrift}px)`,
      );
    },
  },
  // Continuing a long Claude-like session (>240 items where the previous turn
  // exceeds WINDOW_MAX_SNAP_ITEMS) must not collapse history on send or shrink
  // to only the tiny active turn when switching back while generating.
  {
    run: "runClaudeContinueTailWindowChecks",
    label: "continuing a long agentic session keeps history mounted on send and switch-back",
    viewports: [DESKTOP],
    verify: (result) => {
      assert.equal(result.rowsAfterSend, 251);
      assert.ok(result.rowsAfterSwitchBack >= 80, `got only ${result.rowsAfterSwitchBack} rows after switch-back`);
    },
  },
  // Desktop smooth upward scrolling colliding with a column-reverse top prepend
  // must not let Blink's stale physical scroll target teleport the viewport.
  {
    run: "runSmoothWheelPrependChecks",
    label: "smooth upward wheel scrolling does not teleport when loading earlier history",
    viewports: [DESKTOP],
    verify: (result) => {
      assert.ok(result.afterRows > result.beforeRows);
      assert.ok(
        result.deferredDelta <= 260,
        `deferred smooth wheel preload teleported (${result.deferredDelta}px)`,
      );
      assert.ok(
        result.jumpDelta <= result.sweepPx + 300,
        `smooth prepend teleported (${result.beforeScrollTop} -> ${result.afterScrollTop})`,
      );
    },
  },
  // Real compositor-thread mouse wheel scrolling across an async React top
  // prepend must not let Blink's compositor sync a stale physical offset and
  // teleport the viewport upward by the newly prepended height.
  {
    label: "compositor-thread mouse wheel does not teleport across top prepend",
    viewports: [DESKTOP],
    runPage: async (page) => {
      const cdp = await page.context().newCDPSession(page);
      const start = await page.evaluate(async () => {
        const settle = (ms = 200) => new Promise((r) => setTimeout(r, ms));
        const stamp = "2026-12-21T02:20:00Z";
        const exchanges = [];
        for (let i = 0; i < 200; i += 1) {
          exchanges.push({ seq: i * 2 + 1, role: "user", content: `Question ${i}`, timestamp: stamp });
          exchanges.push({
            seq: i * 2 + 2,
            role: "agent",
            content: `Answer ${i}\n\n${"markdown text ".repeat(15)}`,
            timestamp: stamp,
          });
        }
        window.check.replaceSession({ key: "compositor-wheel-prepend", exchanges, exchange_aux: {}, pending: true });
        await settle(350);
        const el = [...document.querySelectorAll("div")].find(
          (n) => getComputedStyle(n).overflowY === "auto" && n.querySelector("[data-timeline-index]"),
        );
        el.scrollTop = -(el.scrollHeight - el.clientHeight - 1050);
        await settle(250);
        const r = el.getBoundingClientRect();
        return {
          x: Math.round(r.left + r.width / 2),
          y: Math.round(r.top + r.height / 2),
          scrollTop: Math.round(el.scrollTop),
          rows: el.querySelectorAll("[data-timeline-index]").length,
        };
      });

      await cdp.send("Input.synthesizeScrollGesture", {
        x: start.x,
        y: start.y,
        yDistance: 1000,
        speed: 1200,
        gestureSourceType: "mouse",
      });
      await page.waitForTimeout(300);

      const after = await page.evaluate(() => {
        const el = [...document.querySelectorAll("div")].find(
          (n) => getComputedStyle(n).overflowY === "auto" && n.querySelector("[data-timeline-index]"),
        );
        return {
          scrollTop: Math.round(el.scrollTop),
          rows: el.querySelectorAll("[data-timeline-index]").length,
        };
      });
      const delta = after.scrollTop - start.scrollTop;
      return {
        passed: after.rows > start.rows && Math.abs(delta + 1000) <= 150,
        startRows: start.rows,
        afterRows: after.rows,
        delta,
      };
    },
    verify: (result) => {
      assert.ok(result.afterRows > result.startRows, `expected prepend (${result.startRows} -> ${result.afterRows})`);
      assert.ok(
        Math.abs(result.delta + 1000) <= 150,
        `compositor wheel teleported across top prepend (delta=${result.delta}px, expected ~ -1000px)`,
      );
    },
  },
  // --- Window invariants, restore, retries and clamp guards ----------------
  // Truncating a session (message edit) must never leave a tail window whose
  // start fell past the new length mounted empty, and a detached window whose
  // end was clamped must reattach instead of stranding load-newer.
  {
    run: "runWindowShrinkChecks",
    label: "truncated sessions never render an empty or stuck detached window",
    viewports: [DESKTOP],
  },
  // A stale running task card must still apply its server verdict when the
  // timeline rebuilds mid-request, and retry after failures or running replies.
  {
    run: "runToolReconcileChecks",
    label: "running task reconciliation survives rebuilds and retries transient failures",
    viewports: [DESKTOP],
  },
  // A consumed viewport restore is cleared so reopening the drawer/viewer
  // does not replay the old scroll position on a fresh mount.
  {
    run: "runRestoreConsumptionChecks",
    label: "a consumed viewport restore is not replayed after remount",
    viewports: [DESKTOP],
  },
  // A browser top-edge shrink clamp must refresh the stale reading anchor so
  // later streamed growth restores the paused reader instead of pushing them up.
  {
    run: "runTopShrinkClampGrowthChecks",
    label: "growth after a top shrink clamp keeps the paused reading row",
  },
  // Fast upward wheel scrolling right after a top prepend is user scrolling,
  // not a stale compositor offset, and must not snap back by the prepended height.
  {
    run: "runPrependGuardWheelChecks",
    label: "fast upward wheel after top prepend is not snapped back",
    viewports: [DESKTOP],
  },
  // In-session content search: header toggle and Ctrl+F open the find bar,
  // matches outside the mounted tail window jump into view with <mark>
  // highlights, Enter/Shift+Enter cycle with wrap-around, no-match disables
  // navigation, Escape closes and clears, and a match inside collapsed tool
  // output expands the card to show the highlighted terminal output.
  {
    run: "runInSessionSearchChecks",
    label: "in-session search jumps, highlights, cycles, and reveals collapsed matches",
  },
  // A paused reader at the very top edge (scrollTop === -maxScroll) must stay
  // sub-pixel steady while bottom text streams in fractional line heights.
  {
    run: "runTopEdgeStreamingStabilityChecks",
    label: "top-edge paused reader does not jitter during fractional bottom streaming",
  },
]);
