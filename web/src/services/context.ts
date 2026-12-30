export type ClientSelectionItem = {
  file_path: string;
  start_line?: number;
  end_line?: number;
  line_ranges?: Array<{ start_line: number; end_line: number }>;
  text?: string;
};

export type ClientSelection = {
  items: ClientSelectionItem[];
};

export type ClientContext = {
  current_root: string;
  plugin_catalog?: string;
  selection?: ClientSelection;
};

export type SelectionInputItem = {
  filePath: string;
  startLine?: number;
  endLine?: number;
  lineRanges?: Array<{ startLine: number; endLine: number }>;
  text?: string;
};

type ContextInput = {
  currentRoot: string;
  pluginCatalog?: string | null;
  selections?: SelectionInputItem[] | null;
};

function serializeSelectionItem(item: SelectionInputItem): ClientSelectionItem {
  return {
    file_path: item.filePath,
    start_line: item.startLine,
    end_line: item.endLine,
    line_ranges:
      item.lineRanges && item.lineRanges.length > 0
        ? item.lineRanges.map((r) => ({
            start_line: r.startLine,
            end_line: r.endLine,
          }))
        : undefined,
    text: item.text,
  };
}

export function buildClientContext(input: ContextInput): ClientContext {
  const ctx: ClientContext = {
    current_root: input.currentRoot,
  };
  if (input.pluginCatalog) {
    ctx.plugin_catalog = input.pluginCatalog;
  }
  const items = (input.selections || []).filter((item) => Boolean(item?.filePath));
  if (items.length > 0) {
    ctx.selection = {
      items: items.map(serializeSelectionItem),
    };
  }
  return ctx;
}
