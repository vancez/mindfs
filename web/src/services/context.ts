export type ClientContext = {
  current_root: string;
  plugin_catalog?: string;
  selection?: {
    file_path: string;
    start_line?: number;
    end_line?: number;
    line_ranges?: Array<{ start_line: number; end_line: number }>;
    text?: string;
  };
};

type ContextInput = {
  currentRoot: string;
  pluginCatalog?: string | null;
  selection?: {
    filePath: string;
    startLine?: number;
    endLine?: number;
    lineRanges?: Array<{ startLine: number; endLine: number }>;
    text?: string;
  } | null;
};

export function buildClientContext(input: ContextInput): ClientContext {
  const ctx: ClientContext = {
    current_root: input.currentRoot,
  };
  if (input.pluginCatalog) {
    ctx.plugin_catalog = input.pluginCatalog;
  }
  if (input.selection) {
    ctx.selection = {
      file_path: input.selection.filePath,
      start_line: input.selection.startLine,
      end_line: input.selection.endLine,
      line_ranges:
        input.selection.lineRanges && input.selection.lineRanges.length > 1
          ? input.selection.lineRanges.map((r) => ({
              start_line: r.startLine,
              end_line: r.endLine,
            }))
          : undefined,
      text: input.selection.text,
    };
  }
  return ctx;
}
