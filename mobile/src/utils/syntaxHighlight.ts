/**
 * Zero-dependency Desktop-parity multi-language syntax highlighter & unified diff parser
 * for React Native. Produces lightweight `{ text, kind? }[]` token spans with adjacent
 * same-kind coalescing so native `<Text>` nesting stays minimal for 60fps rendering.
 */

export type SyntaxTokenKind =
  | 'kw'
  | 'typ'
  | 'fn'
  | 'str'
  | 'num'
  | 'com'
  | 'attr'
  | 'prop'
  | 'const'
  | 'tag';

export interface SyntaxSpan {
  text: string;
  kind?: SyntaxTokenKind;
}

export interface SyntaxTokenStyle {
  color: string;
  fontWeight?: '500' | '600';
  fontStyle?: 'italic';
}

const DARK_TOKEN_STYLES: Readonly<Record<SyntaxTokenKind, SyntaxTokenStyle>> = Object.freeze({
  kw: Object.freeze({ color: '#c084fc', fontWeight: '500' }),
  typ: Object.freeze({ color: '#38bdf8' }),
  fn: Object.freeze({ color: '#60a5fa' }),
  str: Object.freeze({ color: '#86efac' }),
  num: Object.freeze({ color: '#fbbf24' }),
  com: Object.freeze({ color: '#7c8ca3', fontStyle: 'italic' }),
  attr: Object.freeze({ color: '#f59e0b' }),
  prop: Object.freeze({ color: '#7dd3fc' }),
  const: Object.freeze({ color: '#67e8f9' }),
  tag: Object.freeze({ color: '#f472b6' }),
});

const LIGHT_TOKEN_STYLES: Readonly<Record<SyntaxTokenKind, SyntaxTokenStyle>> = Object.freeze({
  kw: Object.freeze({ color: '#6d28d9', fontWeight: '600' }),
  typ: Object.freeze({ color: '#0369a1' }),
  fn: Object.freeze({ color: '#1d4ed8' }),
  str: Object.freeze({ color: '#15803d' }),
  num: Object.freeze({ color: '#b45309' }),
  com: Object.freeze({ color: '#64748b', fontStyle: 'italic' }),
  attr: Object.freeze({ color: '#b45309' }),
  prop: Object.freeze({ color: '#0284c7' }),
  const: Object.freeze({ color: '#0e7490' }),
  tag: Object.freeze({ color: '#be185d' }),
});

export function getSyntaxTokenColor(
  kind: SyntaxTokenKind,
  mode: 'dark' | 'light',
): SyntaxTokenStyle {
  return mode === 'light' ? LIGHT_TOKEN_STYLES[kind] : DARK_TOKEN_STYLES[kind];
}

const HL_LANG_EXT_MAP: Record<string, string> = {
  java: 'java',
  kt: 'kotlin',
  kts: 'kotlin',
  kotlin: 'kotlin',
  groovy: 'java',
  gradle: 'java',
  scala: 'java',
  js: 'js',
  mjs: 'js',
  cjs: 'js',
  jsx: 'js',
  node: 'js',
  nodejs: 'js',
  javascript: 'js',
  ts: 'ts',
  mts: 'ts',
  cts: 'ts',
  tsx: 'ts',
  typescript: 'ts',
  css: 'css',
  scss: 'css',
  sass: 'css',
  less: 'css',
  styl: 'css',
  go: 'go',
  golang: 'go',
  rs: 'rust',
  rust: 'rust',
  py: 'python',
  pyw: 'python',
  pyi: 'python',
  python: 'python',
  python3: 'python',
  json: 'json',
  jsonc: 'json',
  json5: 'json',
  yml: 'yaml',
  yaml: 'yaml',
  toml: 'ini',
  ini: 'ini',
  properties: 'ini',
  conf: 'ini',
  cfg: 'ini',
  env: 'ini',
  sql: 'sql',
  html: 'markup',
  htm: 'markup',
  xml: 'markup',
  xhtml: 'markup',
  svg: 'markup',
  vue: 'markup',
  svelte: 'markup',
  jsp: 'markup',
  ftl: 'markup',
  xsl: 'markup',
  markup: 'markup',
  sh: 'bash',
  bash: 'bash',
  zsh: 'bash',
  fish: 'bash',
  shell: 'bash',
  ps1: 'powershell',
  psm1: 'powershell',
  psd1: 'powershell',
  powershell: 'powershell',
  dockerfile: 'dockerfile',
  c: 'cpp',
  h: 'cpp',
  cc: 'cpp',
  cpp: 'cpp',
  cxx: 'cpp',
  hpp: 'cpp',
  hh: 'cpp',
  hxx: 'cpp',
  'c++': 'cpp',
  cs: 'csharp',
  csharp: 'csharp',
  'c#': 'csharp',
  swift: 'swift',
  dart: 'dart',
  php: 'php',
  rb: 'ruby',
  ruby: 'ruby',
  proto: 'proto',
  md: 'markdown',
  markdown: 'markdown',
  mdx: 'markdown',
  rmd: 'markdown',
  diff: 'diff',
  patch: 'diff',
};

export function detectCodeLangFromPath(langOrPath?: string): string {
  const raw = String(langOrPath || '').trim();
  if (!raw) return '';
  const low = raw.toLowerCase();
  if (HL_LANG_EXT_MAP[low]) return HL_LANG_EXT_MAP[low];
  const clean = low
    .replace(/[?#].*$/, '')
    .replace(/:\d+(?::\d+)?$/, '')
    .replace(/\\/g, '/');
  const base = clean.split('/').pop() || clean;
  if (/^dockerfile(?:\..+)?$/.test(base)) return 'dockerfile';
  if (base === 'makefile' || base === 'gnumakefile') return 'bash';
  if (base === 'jenkinsfile') return 'java';
  if (base === '.env' || base.startsWith('.env.')) return 'ini';
  if (base === 'pom.xml' || base.endsWith('.csproj') || base.endsWith('.plist')) return 'markup';
  const dot = base.lastIndexOf('.');
  if (dot > 0 && dot < base.length - 1) {
    const ext = base.slice(dot + 1);
    if (HL_LANG_EXT_MAP[ext]) return HL_LANG_EXT_MAP[ext];
  }
  return '';
}

const HL_KW_BY_LANG: Record<string, Set<string>> = {
  java: new Set([
    'package', 'import', 'public', 'private', 'protected', 'static', 'final', 'abstract',
    'class', 'interface', 'record', 'enum', 'extends', 'implements', 'void', 'return',
    'new', 'if', 'else', 'for', 'while', 'do', 'switch', 'case', 'default', 'break',
    'continue', 'try', 'catch', 'finally', 'throw', 'throws', 'this', 'super', 'null',
    'true', 'false', 'var', 'sealed', 'non-sealed', 'permits', 'synchronized', 'volatile',
    'transient', 'native', 'strictfp', 'instanceof', 'assert', 'yield', 'boolean', 'int',
    'long', 'double', 'float', 'char', 'byte', 'short', 'when',
  ]),
  kotlin: new Set([
    'package', 'import', 'fun', 'val', 'var', 'class', 'object', 'interface', 'data',
    'sealed', 'enum', 'open', 'override', 'private', 'protected', 'public', 'internal',
    'companion', 'inline', 'suspend', 'return', 'if', 'else', 'when', 'for', 'while',
    'do', 'break', 'continue', 'try', 'catch', 'finally', 'throw', 'this', 'super',
    'null', 'true', 'false', 'is', 'as', 'in', 'out', 'by', 'constructor', 'init',
    'lateinit', 'const', 'typealias', 'abstract', 'final',
  ]),
  js: new Set([
    'import', 'export', 'from', 'default', 'const', 'let', 'var', 'function', 'async',
    'await', 'return', 'if', 'else', 'for', 'of', 'in', 'while', 'do', 'switch', 'case',
    'break', 'continue', 'try', 'catch', 'finally', 'throw', 'new', 'class', 'extends',
    'static', 'get', 'set', 'this', 'super', 'null', 'undefined', 'true', 'false',
    'typeof', 'instanceof', 'void', 'delete', 'yield', 'with', 'debugger', 'require',
    'module', 'exports',
  ]),
  ts: new Set([
    'import', 'export', 'from', 'default', 'const', 'let', 'var', 'function', 'async',
    'await', 'return', 'if', 'else', 'for', 'of', 'in', 'while', 'do', 'switch', 'case',
    'break', 'continue', 'try', 'catch', 'finally', 'throw', 'new', 'class', 'extends',
    'implements', 'interface', 'type', 'enum', 'namespace', 'declare', 'abstract',
    'readonly', 'private', 'public', 'protected', 'static', 'override', 'get', 'set',
    'this', 'super', 'as', 'satisfies', 'keyof', 'typeof', 'instanceof', 'infer', 'is',
    'asserts', 'void', 'delete', 'yield', 'null', 'undefined', 'true', 'false',
    'require', 'module', 'exports',
  ]),
  go: new Set([
    'package', 'import', 'func', 'return', 'var', 'const', 'type', 'struct', 'interface',
    'map', 'chan', 'go', 'defer', 'select', 'case', 'default', 'if', 'else', 'for',
    'range', 'switch', 'break', 'continue', 'fallthrough', 'goto', 'nil', 'true',
    'false', 'iota',
  ]),
  rust: new Set([
    'fn', 'pub', 'let', 'mut', 'const', 'static', 'struct', 'enum', 'trait', 'impl',
    'for', 'in', 'while', 'loop', 'if', 'else', 'match', 'return', 'break', 'continue',
    'use', 'mod', 'crate', 'super', 'self', 'Self', 'where', 'async', 'await', 'move',
    'ref', 'type', 'unsafe', 'extern', 'as', 'dyn', 'true', 'false',
  ]),
  python: new Set([
    'def', 'class', 'return', 'yield', 'async', 'await', 'import', 'from', 'as', 'if',
    'elif', 'else', 'for', 'in', 'while', 'break', 'continue', 'pass', 'try', 'except',
    'finally', 'raise', 'with', 'lambda', 'and', 'or', 'not', 'is', 'None', 'True',
    'False', 'global', 'nonlocal', 'assert', 'del', 'match', 'case', 'self', 'cls',
  ]),
  sql: new Set([
    'SELECT', 'FROM', 'WHERE', 'INSERT', 'INTO', 'VALUES', 'UPDATE', 'SET', 'DELETE',
    'JOIN', 'LEFT', 'RIGHT', 'INNER', 'OUTER', 'FULL', 'CROSS', 'ON', 'GROUP', 'BY',
    'ORDER', 'HAVING', 'LIMIT', 'OFFSET', 'AS', 'AND', 'OR', 'NOT', 'NULL', 'IS', 'IN',
    'EXISTS', 'BETWEEN', 'LIKE', 'ILIKE', 'CASE', 'WHEN', 'THEN', 'ELSE', 'END',
    'DISTINCT', 'UNION', 'ALL', 'CREATE', 'TABLE', 'INDEX', 'UNIQUE', 'PRIMARY', 'KEY',
    'FOREIGN', 'REFERENCES', 'ALTER', 'ADD', 'COLUMN', 'DROP', 'DEFAULT', 'COMMENT',
    'CONSTRAINT', 'IF', 'ASC', 'DESC', 'WITH', 'RECURSIVE', 'OVER', 'PARTITION',
    'ENGINE', 'CHARSET', 'COLLATE', 'AUTO_INCREMENT', 'UNSIGNED', 'TRUE', 'FALSE',
    'BEGIN', 'COMMIT', 'ROLLBACK', 'EXPLAIN', 'ANALYZE', 'TRUNCATE', 'VIEW', 'TRIGGER',
  ]),
  bash: new Set([
    'if', 'then', 'else', 'elif', 'fi', 'for', 'in', 'do', 'done', 'while', 'until',
    'case', 'esac', 'function', 'return', 'exit', 'export', 'local', 'readonly',
    'declare', 'typeset', 'unset', 'shift', 'source', 'eval', 'exec', 'trap', 'set',
    'true', 'false', 'echo', 'printf', 'cd', 'pwd', 'ls', 'grep', 'sed', 'awk', 'curl',
  ]),
  powershell: new Set([
    'function', 'param', 'begin', 'process', 'end', 'if', 'elseif', 'else', 'switch',
    'for', 'foreach', 'while', 'do', 'until', 'break', 'continue', 'return', 'try',
    'catch', 'finally', 'throw', 'trap', 'class', 'enum', 'using', 'filter', 'in',
    'true', 'false', 'null',
  ]),
  dockerfile: new Set([
    'FROM', 'AS', 'RUN', 'CMD', 'LABEL', 'MAINTAINER', 'EXPOSE', 'ENV', 'ADD', 'COPY',
    'ENTRYPOINT', 'VOLUME', 'USER', 'WORKDIR', 'ARG', 'ONBUILD', 'STOPSIGNAL',
    'HEALTHCHECK', 'SHELL',
  ]),
  cpp: new Set([
    'include', 'define', 'ifdef', 'ifndef', 'endif', 'pragma', 'auto', 'bool', 'break',
    'case', 'catch', 'char', 'class', 'const', 'constexpr', 'continue', 'default',
    'delete', 'do', 'double', 'else', 'enum', 'explicit', 'extern', 'false', 'float',
    'for', 'friend', 'goto', 'if', 'inline', 'int', 'long', 'mutable', 'namespace',
    'new', 'noexcept', 'nullptr', 'operator', 'override', 'private', 'protected',
    'public', 'return', 'short', 'signed', 'sizeof', 'static', 'struct', 'switch',
    'template', 'this', 'throw', 'true', 'try', 'typedef', 'typename', 'union',
    'unsigned', 'using', 'virtual', 'void', 'volatile', 'while',
  ]),
  csharp: new Set([
    'using', 'namespace', 'public', 'private', 'protected', 'internal', 'static',
    'readonly', 'const', 'class', 'struct', 'record', 'interface', 'enum', 'abstract',
    'sealed', 'virtual', 'override', 'async', 'await', 'void', 'return', 'new', 'if',
    'else', 'for', 'foreach', 'in', 'while', 'do', 'switch', 'case', 'default', 'break',
    'continue', 'try', 'catch', 'finally', 'throw', 'this', 'base', 'null', 'true',
    'false', 'var', 'bool', 'int', 'long', 'double', 'float', 'decimal', 'string',
    'char', 'byte', 'object', 'get', 'set', 'init', 'where', 'select', 'from',
    'orderby', 'is', 'as', 'typeof', 'nameof',
  ]),
  swift: new Set([
    'import', 'func', 'let', 'var', 'class', 'struct', 'enum', 'protocol', 'extension',
    'public', 'private', 'fileprivate', 'internal', 'open', 'static', 'final',
    'override', 'mutating', 'async', 'await', 'throws', 'rethrows', 'try', 'catch',
    'throw', 'return', 'if', 'else', 'guard', 'switch', 'case', 'default', 'for', 'in',
    'while', 'repeat', 'break', 'continue', 'where', 'self', 'Self', 'super', 'nil',
    'true', 'false', 'init', 'deinit', 'typealias', 'as', 'is',
  ]),
  dart: new Set([
    'import', 'export', 'part', 'library', 'class', 'mixin', 'extension', 'enum',
    'typedef', 'abstract', 'extends', 'implements', 'with', 'final', 'const', 'var',
    'late', 'static', 'void', 'return', 'async', 'await', 'sync', 'yield', 'if', 'else',
    'for', 'in', 'while', 'do', 'switch', 'case', 'default', 'break', 'continue', 'try',
    'on', 'catch', 'finally', 'throw', 'rethrow', 'new', 'this', 'super', 'null',
    'true', 'false', 'is', 'as', 'required', 'get', 'set',
  ]),
  php: new Set([
    'namespace', 'use', 'class', 'interface', 'trait', 'extends', 'implements', 'public',
    'private', 'protected', 'static', 'final', 'abstract', 'function', 'fn', 'return',
    'new', 'if', 'elseif', 'else', 'for', 'foreach', 'as', 'while', 'do', 'switch',
    'case', 'default', 'break', 'continue', 'try', 'catch', 'finally', 'throw', 'const',
    'var', 'echo', 'print', 'null', 'true', 'false', 'array', 'match', 'readonly',
    'enum', 'self', 'parent',
  ]),
  ruby: new Set([
    'def', 'end', 'class', 'module', 'if', 'elsif', 'else', 'unless', 'case', 'when',
    'for', 'in', 'while', 'until', 'do', 'break', 'next', 'redo', 'retry', 'return',
    'yield', 'begin', 'rescue', 'ensure', 'raise', 'self', 'super', 'nil', 'true',
    'false', 'and', 'or', 'not', 'require', 'require_relative', 'include', 'extend',
    'attr_reader', 'attr_writer', 'attr_accessor',
  ]),
  proto: new Set([
    'syntax', 'package', 'import', 'public', 'option', 'message', 'enum', 'service',
    'rpc', 'returns', 'repeated', 'optional', 'required', 'oneof', 'map', 'reserved',
    'extensions', 'extend', 'stream',
  ]),
};

const HL_TYP_BY_LANG: Record<string, Set<string>> = {
  go: new Set([
    'string', 'int', 'int8', 'int16', 'int32', 'int64', 'uint', 'uint8', 'uint16',
    'uint32', 'uint64', 'uintptr', 'float32', 'float64', 'complex64', 'complex128',
    'bool', 'byte', 'rune', 'error', 'any', 'comparable',
  ]),
  rust: new Set([
    'i8', 'i16', 'i32', 'i64', 'i128', 'isize', 'u8', 'u16', 'u32', 'u64', 'u128',
    'usize', 'f32', 'f64', 'bool', 'char', 'str', 'String', 'Vec', 'Option', 'Result',
    'Box', 'Arc', 'Rc', 'HashMap', 'HashSet', 'BTreeMap',
  ]),
  ts: new Set([
    'string', 'number', 'boolean', 'any', 'unknown', 'never', 'object', 'symbol',
    'bigint', 'Promise', 'Array', 'Record', 'Partial', 'Required', 'Readonly', 'Pick',
    'Omit', 'Map', 'Set', 'Buffer', 'Error', 'Date', 'RegExp',
  ]),
  js: new Set([
    'String', 'Number', 'Boolean', 'Object', 'Array', 'Promise', 'Map', 'Set',
    'WeakMap', 'WeakSet', 'Error', 'Date', 'RegExp', 'Buffer', 'JSON', 'Math',
    'console', 'process', 'globalThis', 'window', 'document', 'URL',
  ]),
  python: new Set([
    'int', 'str', 'float', 'bool', 'list', 'dict', 'set', 'tuple', 'bytes', 'bytearray',
    'object', 'type', 'Any', 'Optional', 'Union', 'List', 'Dict', 'Set', 'Tuple',
    'Callable', 'Sequence', 'Iterable', 'Mapping', 'Path',
  ]),
  sql: new Set([
    'VARCHAR', 'CHAR', 'TEXT', 'MEDIUMTEXT', 'LONGTEXT', 'INT', 'INTEGER', 'BIGINT',
    'SMALLINT', 'TINYINT', 'DECIMAL', 'NUMERIC', 'FLOAT', 'DOUBLE', 'BOOLEAN', 'BOOL',
    'DATE', 'TIME', 'DATETIME', 'TIMESTAMP', 'JSON', 'BLOB', 'UUID',
  ]),
  proto: new Set([
    'double', 'float', 'int32', 'int64', 'uint32', 'uint64', 'sint32', 'sint64',
    'fixed32', 'fixed64', 'sfixed32', 'sfixed64', 'bool', 'string', 'bytes',
  ]),
};

const HL_KW_SET = new Set<string>([
  ...HL_KW_BY_LANG.go,
  ...HL_KW_BY_LANG.js,
  ...HL_KW_BY_LANG.python,
  ...HL_KW_BY_LANG.java,
  ...HL_KW_BY_LANG.rust,
  ...HL_KW_BY_LANG.sql,
]);

const HL_TYP_SET = new Set<string>([
  ...HL_TYP_BY_LANG.go,
  ...HL_TYP_BY_LANG.ts,
  ...HL_TYP_BY_LANG.js,
  ...HL_TYP_BY_LANG.rust,
  'String', 'Context', 'Client', 'Transport', 'Dialer', 'Duration', 'Request',
  'Response', 'Handler', 'Server',
]);

interface HighlighterState {
  inBlockComment: boolean;
  inPyTriple: string;
  inXmlComment: boolean;
  mdFenceCh: string;
  mdFenceLen: number;
}

function pushSpan(out: SyntaxSpan[], text: string, kind?: SyntaxTokenKind): void {
  if (!text) return;
  const prev = out.length > 0 ? out[out.length - 1] : null;
  if (prev && prev.kind === kind) {
    prev.text += text;
  } else {
    out.push(kind ? { text, kind } : { text });
  }
}

function tokenizeMarkdownInline(text: string, out: SyntaxSpan[]): void {
  const re = /(`[^`\n]+`|\*\*[^*\n]+\*\*)/g;
  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = re.exec(text)) !== null) {
    if (m.index > last) pushSpan(out, text.slice(last, m.index));
    const tok = m[0];
    last = m.index + tok.length;
    if (tok.startsWith('`')) {
      pushSpan(out, tok, 'str');
    } else {
      pushSpan(out, tok, 'kw');
    }
  }
  if (last < text.length) pushSpan(out, text.slice(last));
}

function tokenizeMarkdownLine(line: string, state: HighlighterState): SyntaxSpan[] {
  if (!line) return [];
  const out: SyntaxSpan[] = [];
  if (state.mdFenceCh) {
    const closeMatch = line.match(/^\s*(`{3,}|~{3,})\s*$/);
    if (
      closeMatch &&
      closeMatch[1][0] === state.mdFenceCh &&
      closeMatch[1].length >= state.mdFenceLen
    ) {
      state.mdFenceCh = '';
      state.mdFenceLen = 0;
      pushSpan(out, line, 'com');
      return out;
    }
    pushSpan(out, line);
    return out;
  }
  const openMatch = line.match(/^\s*(`{3,}|~{3,})[A-Za-z0-9_.+#-]*(?:\s+[^\r\n`~]*)?\s*$/);
  if (openMatch) {
    state.mdFenceCh = openMatch[1][0];
    state.mdFenceLen = openMatch[1].length;
    pushSpan(out, line, 'com');
    return out;
  }
  const hm = line.match(/^(\s*)(#{1,6}\s+)(.*)$/);
  if (hm) {
    pushSpan(out, hm[1]);
    pushSpan(out, hm[2] + hm[3], 'fn');
    return out;
  }
  const bm = line.match(/^(\s*)(?:([-*+•])|(\d+[.)]))(\s+)(.*)$/);
  if (bm) {
    pushSpan(out, bm[1]);
    pushSpan(out, bm[2] || bm[3], 'num');
    pushSpan(out, bm[4]);
    tokenizeMarkdownInline(bm[5], out);
    return out;
  }
  const qm = line.match(/^(\s*)(>\s?)(.*)$/);
  if (qm) {
    pushSpan(out, qm[1]);
    pushSpan(out, qm[2], 'com');
    tokenizeMarkdownInline(qm[3], out);
    return out;
  }
  tokenizeMarkdownInline(line, out);
  return out;
}

function tokenizeJSONLine(line: string): SyntaxSpan[] {
  if (!line) return [];
  const out: SyntaxSpan[] = [];
  const tokenRe =
    /(\/\/[^\n]*|\/\*[\s\S]*?\*\/|"(?:\\.|[^"\\])*"|\b(?:true|false|null)\b|-?\b\d+(?:\.\d+)?(?:[eE][+-]?\d+)?\b)/g;
  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = tokenRe.exec(line)) !== null) {
    if (m.index > last) pushSpan(out, line.slice(last, m.index));
    const tok = m[0];
    last = m.index + tok.length;
    if (tok.startsWith('//') || tok.startsWith('/*')) {
      pushSpan(out, tok, 'com');
    } else if (tok.startsWith('"')) {
      const after = line.slice(last);
      pushSpan(out, tok, /^\s*:/.test(after) ? 'prop' : 'str');
    } else if (tok === 'true' || tok === 'false' || tok === 'null') {
      pushSpan(out, tok, 'kw');
    } else {
      pushSpan(out, tok, 'num');
    }
  }
  if (last < line.length) pushSpan(out, line.slice(last));
  return out;
}

function tokenizeCSSLine(line: string, state: HighlighterState | null): SyntaxSpan[] {
  if (!line) return [];
  const out: SyntaxSpan[] = [];
  let pos = 0;
  if (state?.inBlockComment) {
    const end = line.indexOf('*/');
    if (end === -1) {
      pushSpan(out, line, 'com');
      return out;
    }
    pushSpan(out, line.slice(0, end + 2), 'com');
    state.inBlockComment = false;
    pos = end + 2;
  }
  const rest = line.slice(pos);
  if (!rest) return out;
  const tokenRe =
    /(\/\*[\s\S]*?(?:\*\/|$)|\/\/[^\n]*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|@[A-Za-z_-]+|--[A-Za-z0-9_-]+|#[0-9a-fA-F]{3,8}\b|!important\b|\b\d+(?:\.\d+)?(?:px|rem|em|vh|vw|vmin|vmax|ch|%|s|ms|deg|rad|fr|dpi)?\b|\.[A-Za-z_-][A-Za-z0-9_-]*|::?[A-Za-z_-][A-Za-z0-9_-]*|\b[a-z][a-z0-9-]*(?=\s*:)|\b[A-Za-z_-][A-Za-z0-9_-]*(?=\s*\())/g;
  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = tokenRe.exec(rest)) !== null) {
    if (m.index > last) pushSpan(out, rest.slice(last, m.index));
    const tok = m[0];
    last = m.index + tok.length;
    if (tok.startsWith('/*')) {
      if (state && !tok.endsWith('*/')) state.inBlockComment = true;
      pushSpan(out, tok, 'com');
    } else if (tok.startsWith('//')) {
      pushSpan(out, tok, 'com');
    } else if (tok.startsWith('"') || tok.startsWith("'")) {
      pushSpan(out, tok, 'str');
    } else if (tok.startsWith('@') || tok === '!important') {
      pushSpan(out, tok, 'kw');
    } else if (tok.startsWith('--')) {
      pushSpan(out, tok, 'attr');
    } else if (tok.startsWith('#') || /^\d/.test(tok)) {
      pushSpan(out, tok, 'num');
    } else if (tok.startsWith('.') || tok.startsWith(':')) {
      pushSpan(out, tok, 'typ');
    } else if (rest[last] === '(' || /^\s*\(/.test(rest.slice(last))) {
      pushSpan(out, tok, 'fn');
    } else {
      pushSpan(out, tok, 'prop');
    }
  }
  if (last < rest.length) pushSpan(out, rest.slice(last));
  return out;
}

function tokenizeMarkupLine(line: string, state: HighlighterState | null): SyntaxSpan[] {
  if (!line) return [];
  const out: SyntaxSpan[] = [];
  let pos = 0;
  if (state?.inXmlComment) {
    const end = line.indexOf('-->');
    if (end === -1) {
      pushSpan(out, line, 'com');
      return out;
    }
    pushSpan(out, line.slice(0, end + 3), 'com');
    state.inXmlComment = false;
    pos = end + 3;
  }
  const rest = line.slice(pos);
  if (!rest) return out;
  const tokenRe =
    /(<!--[\s\S]*?(?:-->|$)|<\?xml\b|<!DOCTYPE\b|<!\[CDATA\[|\]\]>|<\/?[A-Za-z][A-Za-z0-9:._-]*|\?>|\/?>|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[#$]\{[^}\n]+\}|(?:[:@#v-][A-Za-z0-9_.:-]+|[A-Za-z_][A-Za-z0-9_.:-]*)(?=\s*=))/g;
  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = tokenRe.exec(rest)) !== null) {
    if (m.index > last) pushSpan(out, rest.slice(last, m.index));
    const tok = m[0];
    last = m.index + tok.length;
    if (tok.startsWith('<!--')) {
      if (state && !tok.endsWith('-->')) state.inXmlComment = true;
      pushSpan(out, tok, 'com');
    } else if (tok === '<?xml' || tok === '<!DOCTYPE' || tok === '<![CDATA[' || tok === ']]>' || tok === '?>') {
      pushSpan(out, tok, 'kw');
    } else if (tok.startsWith('</') || tok.startsWith('<')) {
      const prefix = tok.startsWith('</') ? '</' : '<';
      pushSpan(out, prefix);
      pushSpan(out, tok.slice(prefix.length), 'tag');
    } else if (tok === '>' || tok === '/>') {
      pushSpan(out, tok);
    } else if (tok.startsWith('"') || tok.startsWith("'")) {
      pushSpan(out, tok, 'str');
    } else if (tok.startsWith('#{') || tok.startsWith('${')) {
      pushSpan(out, tok, 'const');
    } else {
      pushSpan(out, tok, 'attr');
    }
  }
  if (last < rest.length) pushSpan(out, rest.slice(last));
  return out;
}

function tokenizeYamlIniLine(line: string, lang: 'yaml' | 'ini'): SyntaxSpan[] {
  if (!line) return [];
  const out: SyntaxSpan[] = [];
  const trimmed = line.trim();
  if (trimmed.startsWith('#') || (lang === 'ini' && trimmed.startsWith(';'))) {
    pushSpan(out, line, 'com');
    return out;
  }
  if (lang === 'ini' && /^\s*\[[^\]]+\]\s*$/.test(line)) {
    pushSpan(out, line, 'typ');
    return out;
  }
  const kv =
    lang === 'yaml'
      ? line.match(/^(\s*(?:-\s+)?)([A-Za-z0-9_./-]+)(\s*:)([\s\S]*)$/)
      : line.match(/^(\s*)([A-Za-z0-9_./-]+)(\s*=\s*)([\s\S]*)$/);
  if (!kv) {
    return tokenizeCodeLineCore(line, 'python', null);
  }
  pushSpan(out, kv[1]);
  pushSpan(out, kv[2], 'prop');
  pushSpan(out, kv[3]);
  const valRaw = kv[4];
  const vTokenRe =
    /(#[^\n]*|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\b(?:true|false|null|yes|no|on|off)\b|\b\d+(?:\.\d+)?\b)/gi;
  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = vTokenRe.exec(valRaw)) !== null) {
    if (m.index > last) pushSpan(out, valRaw.slice(last, m.index));
    const tok = m[0];
    last = m.index + tok.length;
    if (tok.startsWith('#')) {
      pushSpan(out, tok, 'com');
    } else if (tok.startsWith('"') || tok.startsWith("'")) {
      pushSpan(out, tok, 'str');
    } else if (/^\d/.test(tok)) {
      pushSpan(out, tok, 'num');
    } else {
      pushSpan(out, tok, 'kw');
    }
  }
  if (last < valRaw.length) pushSpan(out, valRaw.slice(last));
  return out;
}

function tokenizeCodeLineCore(
  line: string,
  lang: string,
  state: HighlighterState | null,
): SyntaxSpan[] {
  if (!line) return [];
  const l = lang || '';
  if (l === 'json') return tokenizeJSONLine(line);
  if (l === 'css') return tokenizeCSSLine(line, state);
  if (l === 'markup') return tokenizeMarkupLine(line, state);
  if (l === 'yaml' || l === 'ini') return tokenizeYamlIniLine(line, l);
  if (l === 'markdown') {
    const mdState: HighlighterState = state || {
      inBlockComment: false,
      inPyTriple: '',
      inXmlComment: false,
      mdFenceCh: '',
      mdFenceLen: 0,
    };
    return tokenizeMarkdownLine(line, mdState);
  }

  const isHashLang =
    l === 'python' || l === 'bash' || l === 'powershell' || l === 'dockerfile' || l === 'ruby';
  const isSQL = l === 'sql';
  const isRust = l === 'rust';
  const isCStyle = !isHashLang;

  const out: SyntaxSpan[] = [];
  let pos = 0;

  // Continue multi-line block comment or Python triple-quoted string from previous line
  if (state?.inPyTriple) {
    const q = state.inPyTriple;
    const end = line.indexOf(q);
    if (end === -1) {
      pushSpan(out, line, 'str');
      return out;
    }
    pushSpan(out, line.slice(0, end + 3), 'str');
    state.inPyTriple = '';
    pos = end + 3;
  } else if (state?.inBlockComment) {
    const end = line.indexOf('*/');
    if (end === -1) {
      pushSpan(out, line, 'com');
      return out;
    }
    pushSpan(out, line.slice(0, end + 2), 'com');
    state.inBlockComment = false;
    pos = end + 2;
  } else if (isCStyle && !isSQL && /^\s*\*(?:\s|$|\/)/.test(line)) {
    // Mid-Javadoc / mid-block-comment line when a diff hunk starts after `/**`
    const end = line.indexOf('*/');
    if (end === -1) {
      pushSpan(out, line, 'com');
      return out;
    }
    pushSpan(out, line.slice(0, end + 2), 'com');
    pos = end + 2;
  }

  const rest = line.slice(pos);
  if (!rest) return out;

  const kwSet = HL_KW_BY_LANG[l] || HL_KW_SET;
  const typSet = HL_TYP_BY_LANG[l] || HL_TYP_SET;

  let tokenRe: RegExp;
  if (isSQL) {
    tokenRe =
      /(--[^\n]*|\/\*[\s\S]*?(?:\*\/|$)|'(?:''|\\.|[^'\\])*'|"(?:\\.|[^"\\])*"|`[^`]*`|\b0x[0-9a-fA-F]+\b|\b\d+(?:\.\d+)?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g;
  } else if (l === 'python') {
    tokenRe =
      /(#[^\n]*|"""[\s\S]*?(?:"""|$)|'''[\s\S]*?(?:'''|$)|[fFrRbBuU]{0,2}"(?:\\.|[^"\\])*"|[fFrRbBuU]{0,2}'(?:\\.|[^'\\])*'|@[A-Za-z_][A-Za-z0-9_.]*|\b0[xXbBoO][0-9a-fA-F_]+\b|\b\d+(?:_\d+)*(?:\.\d+(?:_\d+)*)?(?:[eE][+-]?\d+)?[jJ]?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g;
  } else if (isHashLang) {
    tokenRe =
      /(#[^\n]*|"(?:\\.|[^"\\])*"|'[^']*'|`[^`]*`|\$\{[^}]+\}|\$[A-Za-z_][A-Za-z0-9_:]*|--?[A-Za-z][A-Za-z0-9_-]*|\b0x[0-9a-fA-F]+\b|\b\d+(?:\.\d+)?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g;
  } else if (isRust) {
    tokenRe =
      /(\/\/[^\n]*|\/\*[\s\S]*?(?:\*\/|$)|#!?\[[^\]]*\]|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])'|'[a-z_][a-z0-9_]*\b|\b[a-z_][a-z0-9_]*!|\b0[xXbBoO][0-9a-fA-F_]+\b|\b\d+(?:_\d+)*(?:\.\d+(?:_\d+)*)?(?:[eE][+-]?\d+)?(?:[iu](?:8|16|32|64|128|size)|f(?:32|64))?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g;
  } else {
    tokenRe =
      /(\/\/[^\n]*|\/\*[\s\S]*?(?:\*\/|$)|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`|@[A-Za-z_][A-Za-z0-9_.]*|\b0[xXbBoO][0-9a-fA-F_]+\b|\b\d+(?:_\d+)*(?:\.\d+(?:_\d+)*)?(?:[eE][+-]?\d+)?[lLfFdDuU]?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g;
  }

  let last = 0;
  let m: RegExpExecArray | null;
  while ((m = tokenRe.exec(rest)) !== null) {
    if (m.index > last) pushSpan(out, rest.slice(last, m.index));
    const tok = m[0];
    last = m.index + tok.length;

    if (tok.startsWith('/*')) {
      if (state && !tok.endsWith('*/')) state.inBlockComment = true;
      pushSpan(out, tok, 'com');
    } else if (
      tok.startsWith('//') ||
      (isSQL && tok.startsWith('--')) ||
      (isHashLang && tok.startsWith('#'))
    ) {
      pushSpan(out, tok, 'com');
    } else if (l === 'python' && (tok.startsWith('"""') || tok.startsWith("'''"))) {
      const q = tok.slice(0, 3);
      if (state && (tok.length < 6 || !tok.endsWith(q))) state.inPyTriple = q;
      pushSpan(out, tok, 'str');
    } else if (
      tok.startsWith('"') ||
      tok.startsWith("'") ||
      tok.startsWith('`') ||
      (l === 'python' && /^[fFrRbBuU]{1,2}["']/.test(tok))
    ) {
      if (isRust && /^'[a-z_][a-z0-9_]*$/.test(tok)) {
        pushSpan(out, tok, 'attr');
      } else {
        pushSpan(out, tok, 'str');
      }
    } else if (
      tok.startsWith('@') ||
      (isRust && (tok.startsWith('#[') || tok.startsWith('#![')))
    ) {
      pushSpan(out, tok, 'attr');
    } else if (isHashLang && (tok.startsWith('$') || tok.startsWith('-'))) {
      pushSpan(out, tok, tok.startsWith('$') ? 'attr' : 'prop');
    } else if (isRust && tok.endsWith('!')) {
      pushSpan(out, tok, 'fn');
    } else if (/^(?:0[xXbBoO][0-9a-fA-F_]+|\d)/.test(tok)) {
      pushSpan(out, tok, 'num');
    } else if (
      kwSet.has(tok) ||
      ((isSQL || l === 'dockerfile' || l === 'powershell') && kwSet.has(tok.toUpperCase())) ||
      (l === 'powershell' && kwSet.has(tok.toLowerCase()))
    ) {
      pushSpan(out, tok, 'kw');
    } else if (typSet.has(tok) || (isSQL && typSet.has(tok.toUpperCase()))) {
      pushSpan(out, tok, 'typ');
    } else if (/^[A-Z][A-Z0-9_]{2,}$/.test(tok) && !isSQL && l !== 'dockerfile') {
      pushSpan(out, tok, 'const');
    } else if (/^[A-Z][A-Za-z0-9_]*$/.test(tok) && tok.length > 1 && !isSQL && l !== 'dockerfile') {
      pushSpan(out, tok, 'typ');
    } else if (rest[last] === '(') {
      pushSpan(out, tok, 'fn');
    } else {
      pushSpan(out, tok);
    }
  }
  if (last < rest.length) pushSpan(out, rest.slice(last));
  return out;
}

export interface CodeHighlighter {
  lang: string;
  reset(): void;
  tokenizeLine(line: string): SyntaxSpan[];
  /** Tokenize against a cloned state so deleted diff lines cannot corrupt subsequent lines. */
  tokenizeLinePeek(line: string): SyntaxSpan[];
}

export function createCodeHighlighter(langOrPath?: string): CodeHighlighter {
  const lang = detectCodeLangFromPath(langOrPath);
  const state: HighlighterState = {
    inBlockComment: false,
    inPyTriple: '',
    inXmlComment: false,
    mdFenceCh: '',
    mdFenceLen: 0,
  };

  return {
    lang,
    reset() {
      state.inBlockComment = false;
      state.inPyTriple = '';
      state.inXmlComment = false;
      state.mdFenceCh = '';
      state.mdFenceLen = 0;
    },
    tokenizeLine(line: string): SyntaxSpan[] {
      const s = String(line ?? '');
      if (!s) return [];
      if (!lang) return [{ text: s }];
      return tokenizeCodeLineCore(s, lang, state);
    },
    tokenizeLinePeek(line: string): SyntaxSpan[] {
      const s = String(line ?? '');
      if (!s) return [];
      if (!lang) return [{ text: s }];
      const cloned: HighlighterState = { ...state };
      return tokenizeCodeLineCore(s, lang, cloned);
    },
  };
}

export interface ParsedDiffLine {
  raw: string;
  kind: 'file' | 'hunk' | 'add' | 'del' | 'ctx';
  oldLine?: number;
  newLine?: number;
  sign: string;
  code: string;
  filePath?: string;
  tokens?: SyntaxSpan[];
}

function cleanDiffPath(rawPath: string): string {
  let p = String(rawPath || '').trim();
  if ((p.startsWith('"') && p.endsWith('"')) || (p.startsWith("'") && p.endsWith("'"))) {
    p = p.slice(1, -1);
  }
  p = p.replace(/\t.*$/, '').trim();
  if (p.startsWith('a/') || p.startsWith('b/')) {
    p = p.slice(2);
  }
  return p;
}

function isGitDiffMetaLine(ln: string): boolean {
  return (
    /^index\s+[0-9a-f]+\.\.[0-9a-f]+/i.test(ln) ||
    /^(?:new|deleted|old)\s+file\s+mode\s+\d+/.test(ln) ||
    /^(?:old|new)\s+mode\s+\d+/.test(ln) ||
    /^(?:similarity|dissimilarity)\s+index\s+/.test(ln) ||
    /^(?:rename|copy)\s+(?:from|to)\s+/.test(ln) ||
    /^Binary files\s+/.test(ln)
  );
}

export function parseAndHighlightDiff(
  rawDiff: string,
  defaultFilePath?: string,
): ParsedDiffLine[] {
  const text = String(rawDiff ?? '');
  if (!text) return [];
  const rawLines = text.split('\n');
  const out: ParsedDiffLine[] = [];

  let curFile = defaultFilePath ? cleanDiffPath(defaultFilePath) : '';
  let hl: CodeHighlighter | null = curFile ? createCodeHighlighter(curFile) : null;
  let oldLine = 0;
  let newLine = 0;
  let hasHunk = false;

  const switchFile = (fp: string) => {
    const stripped = String(fp || '')
      .replace(/\s+\([^)]*\)\s*$/, '')
      .replace(/\s+\[[^\]]*\]\s*$/, '')
      .trim();
    const cleaned = cleanDiffPath(stripped);
    if (!cleaned || cleaned === '/dev/null') return;
    curFile = cleaned;
    const nextLang = detectCodeLangFromPath(curFile);
    if (nextLang) {
      hl = createCodeHighlighter(curFile);
    } else if (hl) {
      hl.reset();
    }
    hasHunk = false;
    oldLine = 0;
    newLine = 0;
  };

  for (let i = 0; i < rawLines.length; i++) {
    const raw = rawLines[i];

    // 1. `diff --git a/... b/...`
    if (raw.startsWith('diff --git ')) {
      const m = raw.match(/^diff --git\s+(?:"?a\/([^"\s]+)"?)\s+(?:"?b\/([^"\s]+)"?)/);
      if (m?.[2]) {
        switchFile(m[2]);
      } else {
        const parts = raw.trim().split(/\s+/);
        const lastPart = parts[parts.length - 1] || '';
        if (lastPart) switchFile(lastPart);
      }
      out.push({
        raw,
        kind: 'file',
        sign: '',
        code: raw,
        filePath: curFile || undefined,
      });
      continue;
    }

    // 2. `=== FILE: path ===`
    if (raw.startsWith('=== FILE:')) {
      const fp = raw.replace(/^=== FILE:\s*/, '').replace(/\s*===\s*$/, '').trim();
      if (fp) switchFile(fp);
      out.push({
        raw,
        kind: 'file',
        sign: '',
        code: raw,
        filePath: curFile || undefined,
      });
      continue;
    }

    // 3. `+++ b/...` or `--- a/...`
    if (raw.startsWith('+++ ')) {
      const fp = raw.slice(4).trim();
      if (fp && fp !== '/dev/null') switchFile(fp);
      out.push({
        raw,
        kind: 'file',
        sign: '',
        code: raw,
        filePath: curFile || undefined,
      });
      continue;
    }
    if (raw.startsWith('--- ')) {
      const fp = raw.slice(4).trim();
      if (!curFile && fp && fp !== '/dev/null') switchFile(fp);
      out.push({
        raw,
        kind: 'file',
        sign: '',
        code: raw,
        filePath: curFile || undefined,
      });
      continue;
    }

    // 4. Git file metadata lines (`index ...`, `new file mode ...`, etc.)
    if (isGitDiffMetaLine(raw)) {
      out.push({
        raw,
        kind: 'file',
        sign: '',
        code: raw,
        filePath: curFile || undefined,
      });
      continue;
    }

    // 5. Hunk header `@@ -oldStart[,oldLen] +newStart[,newLen] @@`
    if (raw.startsWith('@@')) {
      const hm = raw.match(/^@@\s*-(\d+)(?:,\d+)?\s+\+(\d+)(?:,\d+)?\s*@@/);
      if (hm) {
        oldLine = Number(hm[1]);
        newLine = Number(hm[2]);
        hasHunk = true;
      }
      hl?.reset();
      out.push({
        raw,
        kind: 'hunk',
        sign: '',
        code: raw,
        filePath: curFile || undefined,
      });
      continue;
    }

    // 6. `\ No newline at end of file`
    if (raw.startsWith('\\ No newline')) {
      out.push({
        raw,
        kind: 'ctx',
        sign: '',
        code: raw,
        filePath: curFile || undefined,
        tokens: [{ text: raw, kind: 'com' }],
      });
      continue;
    }

    // 7. Numbered diff snippet lines: `L123: +code`, `L123: -code`, `L123:  code`, `L123:`
    const lm = raw.match(/^L(\d+):\s?(.*)$/);
    if (lm) {
      const lineNo = Number(lm[1]);
      newLine = lineNo + 1;
      const body = lm[2];
      const sig = body.startsWith('+') ? '+' : body.startsWith('-') ? '-' : ' ';
      const code = body.startsWith('+') || body.startsWith('-') || body.startsWith(' ') ? body.slice(1) : body;
      if (sig === '+') {
        out.push({
          raw,
          kind: 'add',
          newLine: lineNo,
          sign: '+',
          code,
          filePath: curFile || undefined,
          tokens: hl ? hl.tokenizeLine(code) : code ? [{ text: code }] : [],
        });
      } else if (sig === '-') {
        const oNum = hasHunk ? oldLine++ : lineNo;
        out.push({
          raw,
          kind: 'del',
          oldLine: oNum,
          sign: '-',
          code,
          filePath: curFile || undefined,
          tokens: hl ? hl.tokenizeLinePeek(code) : code ? [{ text: code }] : [],
        });
      } else {
        const oNum = hasHunk ? oldLine++ : lineNo;
        out.push({
          raw,
          kind: 'ctx',
          oldLine: oNum,
          newLine: lineNo,
          sign: ' ',
          code,
          filePath: curFile || undefined,
          tokens: hl ? hl.tokenizeLine(code) : code ? [{ text: code }] : [],
        });
      }
      continue;
    }

    // 8. Added line (`+...`)
    if (raw.startsWith('+')) {
      const code = raw.slice(1);
      const lnNum = hasHunk ? newLine++ : undefined;
      out.push({
        raw,
        kind: 'add',
        newLine: lnNum,
        sign: '+',
        code,
        filePath: curFile || undefined,
        tokens: hl ? hl.tokenizeLine(code) : code ? [{ text: code }] : [],
      });
      continue;
    }

    // 9. Deleted line (`-...` or indented `   -...` from StarHelm CR diff)
    // Use peek so deleted partial comments don't corrupt later lines
    if (raw.startsWith('-') || /^\s{1,7}-/.test(raw)) {
      const trimmed = raw.replace(/^\s{1,7}(?=-)/, '');
      const code = trimmed.slice(1);
      const lnNum = hasHunk ? oldLine++ : undefined;
      out.push({
        raw,
        kind: 'del',
        oldLine: lnNum,
        sign: '-',
        code,
        filePath: curFile || undefined,
        tokens: hl ? hl.tokenizeLinePeek(code) : code ? [{ text: code }] : [],
      });
      continue;
    }

    // 10. Context line (` ...`)
    if (raw.startsWith(' ')) {
      const code = raw.slice(1);
      const oNum = hasHunk ? oldLine++ : undefined;
      const nNum = hasHunk ? newLine++ : undefined;
      out.push({
        raw,
        kind: 'ctx',
        oldLine: oNum,
        newLine: nNum,
        sign: ' ',
        code,
        filePath: curFile || undefined,
        tokens: hl ? hl.tokenizeLine(code) : code ? [{ text: code }] : [],
      });
      continue;
    }

    // 11. Empty or unprefixed fallback line
    const isTrailingEmpty = raw === '' && i === rawLines.length - 1;
    const oNum = hasHunk && !isTrailingEmpty ? oldLine++ : undefined;
    const nNum = hasHunk && !isTrailingEmpty ? newLine++ : undefined;
    out.push({
      raw,
      kind: 'ctx',
      oldLine: oNum,
      newLine: nNum,
      sign: ' ',
      code: raw,
      filePath: curFile || undefined,
      tokens: hl ? hl.tokenizeLine(raw) : raw ? [{ text: raw }] : [],
    });
  }

  return out;
}
