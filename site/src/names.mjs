// DESIGN.md, Typography: command, setting, flag and file names are monospace. Reviewed text
// reaches the site as plain strings, some with Markdown backticks, so the names are found here.
const patterns = [
  /`([^`]+)`/,
  /(?<![\w-])--[a-z][\w-]*(?:=[\w<>-]+)?/,
  /(?<![\w./-])arboveil (?!(?:is|not|for|on|use|error)(?![a-z-]))(?:(?:wt|db|skill|bypass) )?(?:--)?[a-z]+(?:-[a-z]+)*/,
  /(?<![\w-])(?:npm (?:install|update|uninstall) -g @[\w-]+\/arboveil|git status)(?![\w-])/,
  /(?<![\w./-])(?!Node\.js|Next\.js)(?:[\w-]+\/)*\.?[\w-]+(?:\.[\w-]+)*\.(?:toml|json|mjs|js|md|sqlite|ya?ml|lock)(?![\w/])/,
  /(?<!\w)\.env(?:\.[a-z]+)?(?![\w])|(?<![\w-])SHA256SUMS(?![\w-])/,
  /\$?(?<![\w])(?:PORT|[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+)(?![\w])/,
  /(?<![\w./-])[a-z][a-z0-9]*(?:_[a-z0-9]+)+(?:\[\])?(?![\w])/,
  /(?<![\w./-])[a-z_]{2,}(?:\[\])?(?:\.(?:<[a-z]+>|[a-z_]{2,}(?:\[\])?))+(?![\w])/,
];
const name = new RegExp(patterns.map((p) => p.source).join('|'), 'g');
const escape = (s) => s.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c]);

// A line must not break after a flag's dashes.
const hold = (html) => html.replace(/(?<![\w-])--?[a-z][\w-]*/g, '<span class="flag">$&</span>');
export const flags = (text) => hold(escape(text));

const mark = (text, escape) => {
  let html = '',
    last = 0;
  for (const match of text.matchAll(name)) {
    const found = match[1] ?? match[0];
    html += escape(text.slice(last, match.index));
    html += `<code>${hold(escape(found))}</code>`;
    last = match.index + match[0].length;
  }
  return html + escape(text.slice(last));
};

export const mono = (text) => mark(String(text), escape);

// The same for rendered Markdown, whose text is already escaped and whose code is already marked.
export const monoHtml = (html) =>
  html
    .split(/(<pre[\s\S]*?<\/pre>|<code[\s\S]*?<\/code>|<[^>]*>)/)
    .map((part) => {
      if (part.startsWith('<pre')) return part;
      if (part.startsWith('<code')) return part.replace(/(>)([^<]*)/, (_, open, text) => open + hold(text));
      return part.startsWith('<') ? part : mark(part, (s) => s);
    })
    .join('');
