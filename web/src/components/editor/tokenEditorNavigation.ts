const LINE_BOUNDARY_MIN_TOLERANCE_PX = 4;
const LINE_BOUNDARY_MAX_TOLERANCE_PX = 10;
const LINE_BOUNDARY_TOLERANCE_RATIO = 0.4;

function isBlockBoundaryElement(node: Node): boolean {
  if (node.nodeType !== Node.ELEMENT_NODE) {
    return false;
  }
  const tag = (node as Element).tagName;
  return tag === "P" || tag === "DIV";
}

function getNodeLogicalLength(node: Node): number {
  if (node.nodeType === Node.TEXT_NODE) {
    return node.nodeValue?.length ?? 0;
  }
  if (node.nodeType === Node.ELEMENT_NODE) {
    const el = node as Element;
    if (el.tagName === "BR") {
      return 1;
    }
    let total = 0;
    for (let child = el.firstChild; child; child = child.nextSibling) {
      total += getNodeLogicalLength(child);
    }
    if (isBlockBoundaryElement(el)) {
      total += 1;
    }
    return total;
  }
  return 0;
}

export function getCaretLogicalOffset(
  root: HTMLElement,
  targetNode: Node | null,
  targetOffset: number,
): number | null {
  if (!targetNode || !root.contains(targetNode)) {
    return null;
  }
  let offset = 0;
  let found = false;

  const visit = (node: Node): void => {
    if (found) {
      return;
    }
    if (node === targetNode) {
      if (node.nodeType === Node.TEXT_NODE) {
        const len = node.nodeValue?.length ?? 0;
        offset += Math.max(0, Math.min(targetOffset, len));
      } else {
        const children = node.childNodes;
        const limit = Math.max(0, Math.min(targetOffset, children.length));
        for (let i = 0; i < limit; i += 1) {
          offset += getNodeLogicalLength(children[i]);
        }
      }
      found = true;
      return;
    }
    if (node.nodeType === Node.TEXT_NODE) {
      offset += node.nodeValue?.length ?? 0;
      return;
    }
    if (node.nodeType === Node.ELEMENT_NODE) {
      const el = node as Element;
      if (el.tagName === "BR") {
        offset += 1;
        return;
      }
      for (let child = el.firstChild; child; child = child.nextSibling) {
        visit(child);
        if (found) {
          return;
        }
      }
      if (node !== root && isBlockBoundaryElement(el)) {
        offset += 1;
      }
    }
  };

  visit(root);
  return found ? offset : null;
}

function getLineTolerancePx(root: HTMLElement): number {
  const computedLineHeight = parseFloat(window.getComputedStyle(root).lineHeight);
  const lineHeight = Number.isFinite(computedLineHeight) && computedLineHeight > 0 ? computedLineHeight : 20;
  return Math.max(
    LINE_BOUNDARY_MIN_TOLERANCE_PX,
    Math.min(LINE_BOUNDARY_MAX_TOLERANCE_PX, lineHeight * LINE_BOUNDARY_TOLERANCE_RATIO),
  );
}

function getRectMidY(rect: Pick<DOMRect, "top" | "bottom">): number {
  return (rect.top + rect.bottom) / 2;
}

function collectVisualLineBounds(root: HTMLElement): { firstLineMid: number; lastLineMid: number } | null {
  let firstLineMid = Infinity;
  let lastLineMid = -Infinity;

  const recordRect = (rect: DOMRect | null | undefined) => {
    if (!rect || rect.height <= 0) {
      return;
    }
    const mid = getRectMidY(rect);
    if (mid < firstLineMid) {
      firstLineMid = mid;
    }
    if (mid > lastLineMid) {
      lastLineMid = mid;
    }
  };

  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT);
  let node: Node | null;
  while ((node = walker.nextNode())) {
    if (node.nodeType === Node.TEXT_NODE) {
      if (!node.nodeValue) {
        continue;
      }
      const range = document.createRange();
      range.selectNodeContents(node);
      for (const rect of Array.from(range.getClientRects())) {
        recordRect(rect);
      }
    } else if (node instanceof HTMLElement) {
      if (node.tagName === "BR" || node.dataset.mindfsTokenNode === "true") {
        recordRect(node.getBoundingClientRect());
      }
    }
  }

  if (!Number.isFinite(firstLineMid) || !Number.isFinite(lastLineMid)) {
    return null;
  }
  return { firstLineMid, lastLineMid };
}

function getNodeClientRects(node: Node): DOMRect[] {
  if (node instanceof HTMLElement) {
    if (node.tagName === "BR" || node.dataset.mindfsTokenNode === "true") {
      const rect = node.getBoundingClientRect();
      return rect.height > 0 ? [rect] : [];
    }
  }
  const range = document.createRange();
  range.selectNodeContents(node);
  const rects = Array.from(range.getClientRects()).filter((rect) => rect.height > 0);
  if (rects.length > 0) {
    return rects;
  }
  if (node instanceof HTMLElement) {
    const rect = node.getBoundingClientRect();
    return rect.height > 0 ? [rect] : [];
  }
  return [];
}

function getFallbackCaretMidY(range: Range): number | null {
  const container = range.startContainer;
  const offset = range.startOffset;

  if (container.nodeType === Node.ELEMENT_NODE) {
    const el = container as HTMLElement;
    const childAfter = el.childNodes[offset];
    if (childAfter) {
      const rects = getNodeClientRects(childAfter);
      if (rects.length > 0) {
        return getRectMidY(rects[0]);
      }
    }
    if (offset > 0) {
      const childBefore = el.childNodes[offset - 1];
      if (childBefore) {
        const rects = getNodeClientRects(childBefore);
        if (rects.length > 0) {
          const lastRect = rects[rects.length - 1];
          if (childBefore instanceof HTMLElement && childBefore.tagName === "BR") {
            return lastRect.bottom + lastRect.height / 2;
          }
          return getRectMidY(lastRect);
        }
      }
    }
    const rect = el.getBoundingClientRect();
    return rect.height > 0 ? getRectMidY(rect) : null;
  }

  if (container.nodeType === Node.TEXT_NODE) {
    const len = container.nodeValue?.length ?? 0;
    if (len > 0) {
      const probeRange = document.createRange();
      const start = Math.max(0, Math.min(offset, len - 1));
      probeRange.setStart(container, start);
      probeRange.setEnd(container, start + 1);
      const rects = Array.from(probeRange.getClientRects()).filter((rect) => rect.height > 0);
      if (rects.length > 0) {
        return getRectMidY(rects[0]);
      }
    }
  }

  return null;
}

function isSoftWrapCaretUpstream(root: HTMLElement, selection: Selection): boolean {
  if (typeof selection.modify !== "function") {
    return false;
  }
  const savedNode = selection.anchorNode;
  const savedOffset = selection.anchorOffset;
  const beforeOffset = getCaretLogicalOffset(root, savedNode, savedOffset);
  if (!savedNode || beforeOffset === null) {
    return false;
  }
  selection.modify("move", "forward", "lineboundary");
  const movedInsideRoot = selection.rangeCount > 0 && root.contains(selection.anchorNode);
  const afterOffset = movedInsideRoot
    ? getCaretLogicalOffset(root, selection.anchorNode, selection.anchorOffset)
    : null;
  if (afterOffset === beforeOffset) {
    // Caret did not move forward on "lineboundary", so it was already at the
    // end of the upper visual line (upstream affinity), which remains intact.
    return true;
  }
  // Caret moved along the lower visual line, so it had downstream affinity.
  // Restoring via collapse() keeps downstream affinity intact.
  selection.collapse(savedNode, savedOffset);
  return false;
}

export function isSelectionAtVisualLineEdge(
  root: HTMLElement | null,
  edge: "first" | "last",
): boolean {
  if (!root) {
    return false;
  }
  const selection = window.getSelection();
  if (!selection || selection.rangeCount === 0 || !selection.isCollapsed) {
    return false;
  }
  const range = selection.getRangeAt(0);
  if (!root.contains(range.startContainer)) {
    return false;
  }

  const bounds = collectVisualLineBounds(root);
  if (!bounds) {
    return true;
  }
  const tolerance = getLineTolerancePx(root);
  if (bounds.lastLineMid - bounds.firstLineMid <= tolerance) {
    return true;
  }

  const caretRects = Array.from(range.getClientRects()).filter((rect) => rect.height > 0);
  if (caretRects.length === 1) {
    const caretMid = getRectMidY(caretRects[0]);
    return edge === "first"
      ? caretMid <= bounds.firstLineMid + tolerance
      : caretMid >= bounds.lastLineMid - tolerance;
  }

  if (caretRects.length >= 2) {
    const mids = caretRects.map((rect) => getRectMidY(rect));
    const topMid = Math.min(...mids);
    const bottomMid = Math.max(...mids);
    if (bottomMid - topMid <= tolerance) {
      return edge === "first"
        ? topMid <= bounds.firstLineMid + tolerance
        : bottomMid >= bounds.lastLineMid - tolerance;
    }
    if (edge === "first") {
      if (topMid > bounds.firstLineMid + tolerance) {
        return false;
      }
      if (bottomMid <= bounds.firstLineMid + tolerance) {
        return true;
      }
      return isSoftWrapCaretUpstream(root, selection);
    }
    if (bottomMid < bounds.lastLineMid - tolerance) {
      return false;
    }
    if (topMid >= bounds.lastLineMid - tolerance) {
      return true;
    }
    return !isSoftWrapCaretUpstream(root, selection);
  }

  const fallbackMid = getFallbackCaretMidY(range);
  if (fallbackMid === null) {
    return true;
  }
  return edge === "first"
    ? fallbackMid <= bounds.firstLineMid + tolerance
    : fallbackMid >= bounds.lastLineMid - tolerance;
}

export function moveSelectionToLineEdgeOrBoxEdge(
  root: HTMLElement | null,
  edge: "start" | "end",
  selectBoxEdge: () => void,
): boolean {
  if (!root) {
    return false;
  }
  const selection = window.getSelection();
  if (!selection || selection.rangeCount === 0 || !selection.isCollapsed) {
    return false;
  }
  if (!root.contains(selection.anchorNode) || typeof selection.modify !== "function") {
    return false;
  }
  const beforeOffset = getCaretLogicalOffset(root, selection.anchorNode, selection.anchorOffset);
  if (beforeOffset === null) {
    return false;
  }

  selection.modify("move", edge === "start" ? "backward" : "forward", "lineboundary");

  const movedInsideRoot = selection.rangeCount > 0 && root.contains(selection.anchorNode);
  const afterOffset = movedInsideRoot
    ? getCaretLogicalOffset(root, selection.anchorNode, selection.anchorOffset)
    : null;

  if (!movedInsideRoot || afterOffset === null || afterOffset === beforeOffset) {
    selectBoxEdge();
    root.scrollTop = edge === "start" ? 0 : root.scrollHeight;
  }
  return true;
}
