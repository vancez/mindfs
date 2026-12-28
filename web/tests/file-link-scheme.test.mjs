import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { after, before, test } from "node:test";
import { createServer } from "vite";

let server;
let buildFileLinkSchemeURL;
let loadFileLinkSchemePreference;
let persistFileLinkSchemePreference;
let normalizeFileLinkSchemePreference;
let validateFileLinkSchemeTemplate;
let FILE_LINK_SCHEME_STORAGE_KEY;

before(async () => {
  server = await createServer({
    root: fileURLToPath(new URL("../", import.meta.url)),
    server: { middlewareMode: true },
    appType: "custom",
    logLevel: "error",
  });
  ({
    buildFileLinkSchemeURL,
    loadFileLinkSchemePreference,
    persistFileLinkSchemePreference,
    normalizeFileLinkSchemePreference,
    validateFileLinkSchemeTemplate,
    FILE_LINK_SCHEME_STORAGE_KEY,
  } = await server.ssrLoadModule("/src/services/fileLinkScheme.ts"));
});

after(async () => {
  await server?.close();
});

test("builds full-path scheme URLs with all four predefined variables and path:1:1 fallback", () => {
  // Windows project + relative file without line/col -> defaults to :1 and :1:1
  assert.equal(
    buildFileLinkSchemeURL("vscode://file/{filePathWithLineCol}", {
      targetPath: "web/src/App.tsx",
      rootPath: "D:\\mindfs\\",
    }),
    "vscode://file/D:/mindfs/web/src/App.tsx:1:1",
  );
  assert.equal(
    buildFileLinkSchemeURL("vscode://file/{filePathWithLine}", {
      targetPath: "web/src/App.tsx",
      rootPath: "D:\\mindfs",
    }),
    "vscode://file/D:/mindfs/web/src/App.tsx:1",
  );
  assert.equal(
    buildFileLinkSchemeURL("custom://open?project={projectPath}&file={filePath}&line={filePathWithLine}&pos={filePathWithLineCol}", {
      targetPath: "web/src/App.tsx",
      rootPath: "D:\\mindfs\\",
    }),
    "custom://open?project=D:/mindfs&file=D:/mindfs/web/src/App.tsx&line=D:/mindfs/web/src/App.tsx:1&pos=D:/mindfs/web/src/App.tsx:1:1",
  );

  // Line only -> column falls back to 1
  assert.equal(
    buildFileLinkSchemeURL("cursor://file/{filePathWithLineCol}", {
      targetPath: "D:/mindfs/web/src/App.tsx#L42-L60",
      rootPath: "D:\\mindfs",
    }),
    "cursor://file/D:/mindfs/web/src/App.tsx:42:1",
  );
  assert.equal(
    buildFileLinkSchemeURL("cursor://file/{filePathWithLine}", {
      targetPath: "D:/mindfs/web/src/App.tsx#L42-L60",
      rootPath: "D:\\mindfs",
    }),
    "cursor://file/D:/mindfs/web/src/App.tsx:42",
  );

  // Explicit line and column (#L12C4 and :12:4)
  assert.equal(
    buildFileLinkSchemeURL("antigravity://file/{filePathWithLineCol}", {
      targetPath: "web/src/App.tsx#L12C4",
      rootPath: "D:\\mindfs",
    }),
    "antigravity://file/D:/mindfs/web/src/App.tsx:12:4",
  );
  assert.equal(
    buildFileLinkSchemeURL("zed://file/{filePathWithLineCol}", {
      targetPath: "file:///D:/mindfs/web/src/App.tsx:88:9",
      rootPath: "D:\\mindfs",
    }),
    "zed://file/D:/mindfs/web/src/App.tsx:88:9",
  );

  // POSIX paths collapse duplicate slash after authority/path while keeping leading slash in query
  assert.equal(
    buildFileLinkSchemeURL("vscode://file/{filePathWithLineCol}", {
      targetPath: "src/index.ts",
      rootPath: "/Users/alice/mindfs/",
    }),
    "vscode://file/Users/alice/mindfs/src/index.ts:1:1",
  );
  assert.equal(
    buildFileLinkSchemeURL("idea://open?project={projectPath}&file={filePath}", {
      targetPath: "src/index.ts#L7",
      rootPath: "/Users/alice/mindfs/",
    }),
    "idea://open?project=/Users/alice/mindfs&file=/Users/alice/mindfs/src/index.ts",
  );
  assert.equal(
    buildFileLinkSchemeURL("file:///{filePath}", {
      targetPath: "/Users/alice/mindfs/README.md",
      rootPath: "/Users/alice/mindfs",
    }),
    "file:///Users/alice/mindfs/README.md",
  );

  // Escapes spaces and URL-breaking characters cleanly
  assert.equal(
    buildFileLinkSchemeURL("vscode://file/{filePathWithLineCol}", {
      targetPath: "docs/100% done.md",
      rootPath: "D:/my repo#1",
    }),
    "vscode://file/D:/my%20repo%231/docs/100%25%20done.md:1:1",
  );
  assert.equal(
    buildFileLinkSchemeURL("myide://open?file={filePath}", {
      targetPath: "docs/a&b=c.md",
      rootPath: "/Users/alice/proj",
    }),
    "myide://open?file=/Users/alice/proj/docs/a%26b%3Dc.md",
  );
});

test("validates scheme templates and rejects unsafe schemes", () => {
  assert.equal(validateFileLinkSchemeTemplate(""), "empty");
  assert.equal(validateFileLinkSchemeTemplate("   "), "empty");
  assert.equal(validateFileLinkSchemeTemplate("not-a-scheme/{filePath}"), "invalidScheme");
  assert.equal(validateFileLinkSchemeTemplate("javascript:alert(1)"), "disallowedScheme");
  assert.equal(validateFileLinkSchemeTemplate("DATA:text/html,hi"), "disallowedScheme");
  assert.equal(validateFileLinkSchemeTemplate("vbscript:msgbox(1)"), "disallowedScheme");
  assert.equal(validateFileLinkSchemeTemplate("vscode://file/{filePathWithLineCol}"), null);
  assert.equal(validateFileLinkSchemeTemplate("my-custom+ide://open?path={filePath}"), null);

  assert.equal(
    buildFileLinkSchemeURL("javascript:alert('{filePath}')", {
      targetPath: "src/a.ts",
      rootPath: "/repo",
    }),
    null,
  );
});

test("persists preference in frontend localStorage only and preserves template across mode toggles", () => {
  const store = new Map();
  globalThis.window = {
    localStorage: {
      getItem: (key) => (store.has(key) ? store.get(key) : null),
      setItem: (key, value) => {
        store.set(key, String(value));
      },
      removeItem: (key) => {
        store.delete(key);
      },
    },
  };

  try {
    assert.deepEqual(loadFileLinkSchemePreference(), { mode: "in-page", template: "" });

    persistFileLinkSchemePreference({
      mode: "scheme",
      template: "vscode://file/{filePathWithLineCol}",
    });
    assert.ok(store.has(FILE_LINK_SCHEME_STORAGE_KEY));
    assert.deepEqual(loadFileLinkSchemePreference(), {
      mode: "scheme",
      template: "vscode://file/{filePathWithLineCol}",
    });

    // Switching back to in-page preserves the saved template for later re-enabling
    persistFileLinkSchemePreference({
      mode: "in-page",
      template: "vscode://file/{filePathWithLineCol}",
    });
    assert.deepEqual(loadFileLinkSchemePreference(), {
      mode: "in-page",
      template: "vscode://file/{filePathWithLineCol}",
    });

    // Invalid stored scheme template falls back safely to in-page
    assert.deepEqual(
      normalizeFileLinkSchemePreference({ mode: "scheme", template: "javascript:alert(1)" }),
      { mode: "in-page", template: "javascript:alert(1)" },
    );

    // Clearing to default removes storage key
    persistFileLinkSchemePreference({ mode: "in-page", template: "" });
    assert.equal(store.has(FILE_LINK_SCHEME_STORAGE_KEY), false);
  } finally {
    delete globalThis.window;
  }
});

test("App wires FileLinkSchemeContext to MarkdownViewer without touching backend preferences", () => {
  const app = readFileSync(new URL("../src/App.tsx", import.meta.url), "utf8");
  const markdownViewer = readFileSync(new URL("../src/components/MarkdownViewer.tsx", import.meta.url), "utf8");
  const preferences = readFileSync(new URL("../src/services/preferences.ts", import.meta.url), "utf8");

  assert.match(app, /loadFileLinkSchemePreference[\s\S]*?persistFileLinkSchemePreference/);
  assert.match(app, /<FileLinkSchemeContext\.Provider value=\{tryOpenFileLinkWithScheme\}>/);
  assert.match(markdownViewer, /if \(openFileLinkWithSchemeRef\.current\?\.\(resolvedPath, root\)\)/);
  assert.doesNotMatch(preferences, /file-link-scheme|fileLinkScheme/i);
});
