import { parseAstroSync } from '@astrojs/compiler-binding';
import { parseSync } from 'oxc-parser';
import { checkTestQuality } from './test-quality.mjs';

// Each exception covers one try block containing only the named storage operation.
const storage = new Map([
  ['site/src/Layout.astro', "document.documentElement.dataset.theme = localStorage.getItem('theme') || '';"],
  ['site/src/client.js', "localStorage.setItem('theme', html.dataset.theme);"],
]);

function fail(path, text, offset, message) {
  const line = text.slice(0, offset).split(/\r\n|[\n\r\u2028\u2029]/).length;
  throw new Error(`${path}:${line}: ${message}`);
}

function syntax(path, text) {
  if (!path.endsWith('.astro')) {
    const { program, comments, errors } = parseSync(path, text);
    const error = errors[0];
    if (error) fail(path, text, error.labels[0]?.start ?? 0, error.message);
    return { program, comments };
  }
  // Astro's tree includes frontmatter, expressions and executable scripts in
  // document coordinates. Markup comments and data scripts are not JS tokens.
  const { ast, diagnostics } = parseAstroSync(text);
  const program = JSON.parse(ast);
  const error = diagnostics.find(d => d.severity === 'error');
  if (error) {
    // A bare script pasted after a document is invalid Astro. If the suffix
    // parses on its own, diagnose its policy violations before the syntax error.
    // @astrojs/compiler-binding reports label.start as a UTF-8 byte offset,
    // while AST end offsets are UTF-16 code units.
    const end = program.body.findLast(node => node.closingElement)?.end;
    if (end && error.labels[0]?.start >= Buffer.byteLength(text.slice(0, end))) {
      const suffix = text.slice(end);
      const parsed = parseSync('suffix.ts', suffix);
      if (!parsed.errors.length) checkTree(path, text, parsed.program, parsed.comments, end);
    }
    throw new Error(`${path}:${error.labels[0]?.line ?? 1}: ${error.text}`);
  }
  return { program, comments: program.comments };
}

function checkTree(path, text, program, comments, offset = 0) {
  for (const comment of comments) {
    const directive = /(@ts-ignore|@ts-nocheck|eslint-disable|oxlint-disable)\b/.exec(comment.value);
    if (directive) fail(path, text, offset + comment.start + 2 + directive.index, `forbidden ${directive[1]}`);
  }
  let exception = storage.get(path);
  function visit(node) {
    if (node.type === 'TryStatement' && node.handler?.body.body.length === 0) {
      const [statement] = node.block.body;
      if (!exception || node.block.body.length !== 1 ||
          text.slice(offset + statement.start, offset + statement.end) !== exception) {
        fail(path, text, offset + node.handler.start, 'empty catch block');
      }
      exception = undefined;
    }
    for (const child of Object.values(node)) {
      if (child && typeof child === 'object') visit(child);
    }
  }
  visit(program);
  if (offset === 0) checkTestQuality(path, text, program);
}

export function checkJS(path, text) {
  const { program, comments } = syntax(path, text);
  checkTree(path, text, program, comments);
}
