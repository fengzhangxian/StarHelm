import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import {
  createCodeHighlighter,
  detectCodeLangFromPath,
  getSyntaxTokenColor,
  parseAndHighlightDiff,
  type SyntaxSpan,
  type SyntaxTokenKind,
} from '../src/utils/syntaxHighlight.ts';

const MOBILE_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

function readMobileFile(relPath: string): string {
  return fs.readFileSync(path.join(MOBILE_ROOT, relPath), 'utf8');
}

function joinSpans(spans: SyntaxSpan[] | undefined): string {
  return (spans || []).map(s => s.text).join('');
}

function assertCoalesced(spans: SyntaxSpan[], expectedText: string): void {
  assert.equal(joinSpans(spans), expectedText, 'spans must reconstruct original line losslessly');
  for (let i = 1; i < spans.length; i++) {
    assert.notEqual(
      spans[i].kind,
      spans[i - 1].kind,
      `adjacent spans at ${i - 1} and ${i} must be coalesced`,
    );
  }
}

function hasToken(spans: SyntaxSpan[], text: string, kind: SyntaxTokenKind): boolean {
  return spans.some(s => s.text === text && s.kind === kind);
}

describe('syntaxHighlight: token color palette (Desktop parity)', () => {
  it('returns exact Desktop dark & light token colors for every SyntaxTokenKind', () => {
    const darkExpected: Record<SyntaxTokenKind, { color: string; fontWeight?: string; fontStyle?: string }> = {
      kw: { color: '#c084fc', fontWeight: '500' },
      typ: { color: '#38bdf8' },
      fn: { color: '#60a5fa' },
      str: { color: '#86efac' },
      num: { color: '#fbbf24' },
      com: { color: '#7c8ca3', fontStyle: 'italic' },
      attr: { color: '#f59e0b' },
      prop: { color: '#7dd3fc' },
      const: { color: '#67e8f9' },
      tag: { color: '#f472b6' },
    };
    const lightExpected: Record<SyntaxTokenKind, { color: string; fontWeight?: string; fontStyle?: string }> = {
      kw: { color: '#6d28d9', fontWeight: '600' },
      typ: { color: '#0369a1' },
      fn: { color: '#1d4ed8' },
      str: { color: '#15803d' },
      num: { color: '#b45309' },
      com: { color: '#64748b', fontStyle: 'italic' },
      attr: { color: '#b45309' },
      prop: { color: '#0284c7' },
      const: { color: '#0e7490' },
      tag: { color: '#be185d' },
    };

    for (const kind of Object.keys(darkExpected) as SyntaxTokenKind[]) {
      assert.deepEqual(getSyntaxTokenColor(kind, 'dark'), darkExpected[kind]);
      assert.deepEqual(getSyntaxTokenColor(kind, 'light'), lightExpected[kind]);
    }
  });
});

describe('syntaxHighlight: detectCodeLangFromPath', () => {
  it('detects languages from bare identifiers, nested paths, Windows paths, and special filenames', () => {
    assert.equal(detectCodeLangFromPath('java'), 'java');
    assert.equal(detectCodeLangFromPath('src/main/java/com/foo/OrderService.java:128'), 'java');
    assert.equal(detectCodeLangFromPath('app\\src\\Main.kt'), 'kotlin');
    assert.equal(detectCodeLangFromPath('pkg/server/handler.go'), 'go');
    assert.equal(detectCodeLangFromPath('mobile/src/App.tsx'), 'ts');
    assert.equal(detectCodeLangFromPath('scripts/build.mjs'), 'js');
    assert.equal(detectCodeLangFromPath('tools/check.py'), 'python');
    assert.equal(detectCodeLangFromPath('db/migrations/V1__init.sql'), 'sql');
    assert.equal(detectCodeLangFromPath('tsconfig.jsonc'), 'json');
    assert.equal(detectCodeLangFromPath('resources/mapper/UserMapper.xml'), 'markup');
    assert.equal(detectCodeLangFromPath('web/App.vue'), 'markup');
    assert.equal(detectCodeLangFromPath('icons/logo.svg?v=2'), 'markup');
    assert.equal(detectCodeLangFromPath('deploy/k8s.yaml'), 'yaml');
    assert.equal(detectCodeLangFromPath('application.properties'), 'ini');
    assert.equal(detectCodeLangFromPath('.env.production'), 'ini');
    assert.equal(detectCodeLangFromPath('styles/theme.scss'), 'css');
    assert.equal(detectCodeLangFromPath('src/lib.rs'), 'rust');
    assert.equal(detectCodeLangFromPath('bin/deploy.sh'), 'bash');
    assert.equal(detectCodeLangFromPath('Makefile'), 'bash');
    assert.equal(detectCodeLangFromPath('scripts/setup.ps1'), 'powershell');
    assert.equal(detectCodeLangFromPath('deploy/Dockerfile.prod'), 'dockerfile');
    assert.equal(detectCodeLangFromPath('native/engine.cpp'), 'cpp');
    assert.equal(detectCodeLangFromPath('src/Program.cs'), 'csharp');
    assert.equal(detectCodeLangFromPath('ios/AppDelegate.swift'), 'swift');
    assert.equal(detectCodeLangFromPath('lib/main.dart'), 'dart');
    assert.equal(detectCodeLangFromPath('public/index.php'), 'php');
    assert.equal(detectCodeLangFromPath('Rakefile.rb'), 'ruby');
    assert.equal(detectCodeLangFromPath('api/order.proto'), 'proto');
    assert.equal(detectCodeLangFromPath('docs/README.md'), 'markdown');
    assert.equal(detectCodeLangFromPath('pom.xml'), 'markup');
    assert.equal(detectCodeLangFromPath('Jenkinsfile'), 'java');
    assert.equal(detectCodeLangFromPath('unknown.xyz'), '');
  });
});

describe('syntaxHighlight: multi-language line tokenizer & stateful multi-line constructs', () => {
  it('highlights Java annotations, keywords, types, constants, functions, strings, and multi-line Javadoc', () => {
    const hl = createCodeHighlighter('OrderService.java');
    assert.equal(hl.lang, 'java');

    const l1 = hl.tokenizeLine('/**');
    assertCoalesced(l1, '/**');
    assert.equal(l1[0].kind, 'com');

    const l2 = hl.tokenizeLine(' * Fetch order by id');
    assertCoalesced(l2, ' * Fetch order by id');
    assert.equal(l2[0].kind, 'com');

    const l3 = hl.tokenizeLine(' */ @Transactional(readOnly = true)');
    assertCoalesced(l3, ' */ @Transactional(readOnly = true)');
    assert.ok(hasToken(l3, ' */', 'com'));
    assert.ok(hasToken(l3, '@Transactional', 'attr'));
    assert.ok(hasToken(l3, 'true', 'kw'));

    const l4 = hl.tokenizeLine('public OrderDto findById(long id) { return MAX_RETRY > 3 ? load("ok") : null; }');
    assertCoalesced(l4, 'public OrderDto findById(long id) { return MAX_RETRY > 3 ? load("ok") : null; }');
    assert.ok(hasToken(l4, 'public', 'kw'));
    assert.ok(hasToken(l4, 'OrderDto', 'typ'));
    assert.ok(hasToken(l4, 'findById', 'fn'));
    assert.ok(hasToken(l4, 'MAX_RETRY', 'const'));
    assert.ok(hasToken(l4, '3', 'num'));
    assert.ok(hasToken(l4, 'load', 'fn'));
    assert.ok(hasToken(l4, '"ok"', 'str'));
    assert.ok(hasToken(l4, 'null', 'kw'));
  });

  it('highlights MyBatis XML tags, attributes, placeholders, and multi-line XML comments', () => {
    const hl = createCodeHighlighter('src/main/resources/mapper/UserMapper.xml');
    assert.equal(hl.lang, 'markup');

    const l1 = hl.tokenizeLine('<select id="findUser" resultMap="BaseResultMap">');
    assertCoalesced(l1, '<select id="findUser" resultMap="BaseResultMap">');
    assert.ok(hasToken(l1, 'select', 'tag'));
    assert.ok(hasToken(l1, 'id', 'attr'));
    assert.ok(hasToken(l1, '"findUser"', 'str'));
    assert.ok(hasToken(l1, 'resultMap', 'attr'));
    assert.ok(hasToken(l1, '"BaseResultMap"', 'str'));

    const l2 = hl.tokenizeLine('  <!-- multi-line xml comment start');
    assertCoalesced(l2, '  <!-- multi-line xml comment start');
    assert.ok(l2.some(s => s.kind === 'com' && s.text.includes('<!--')));

    const l3 = hl.tokenizeLine('  still inside comment --> WHERE id = #{userId} AND tbl = ${tableName}');
    assertCoalesced(l3, '  still inside comment --> WHERE id = #{userId} AND tbl = ${tableName}');
    assert.ok(hasToken(l3, '  still inside comment -->', 'com'));
    assert.ok(hasToken(l3, '#{userId}', 'const'));
    assert.ok(hasToken(l3, '${tableName}', 'const'));

    const l4 = hl.tokenizeLine('</select>');
    assertCoalesced(l4, '</select>');
    assert.ok(hasToken(l4, 'select', 'tag'));
  });

  it('highlights SQL keywords, types, strings, numbers, and comments', () => {
    const hl = createCodeHighlighter('query.sql');
    const line = "select id, CAST(name AS VARCHAR) from users where status = 'active' and score >= 99 -- top";
    const spans = hl.tokenizeLine(line);
    assertCoalesced(spans, line);
    assert.ok(hasToken(spans, 'select', 'kw'));
    assert.ok(hasToken(spans, 'VARCHAR', 'typ'));
    assert.ok(hasToken(spans, 'from', 'kw'));
    assert.ok(hasToken(spans, "'active'", 'str'));
    assert.ok(hasToken(spans, '99', 'num'));
    assert.ok(hasToken(spans, '-- top', 'com'));
  });

  it('highlights TypeScript, Go, JSON, Python, YAML, and Markdown accurately', () => {
    // TypeScript
    const tsHl = createCodeHighlighter('service.ts');
    const tsLine = 'export async function fetchList(limit: number): Promise<string[]> { return []; }';
    const tsSpans = tsHl.tokenizeLine(tsLine);
    assertCoalesced(tsSpans, tsLine);
    assert.ok(hasToken(tsSpans, 'export', 'kw'));
    assert.ok(hasToken(tsSpans, 'fetchList', 'fn'));
    assert.ok(hasToken(tsSpans, 'number', 'typ'));
    assert.ok(hasToken(tsSpans, 'Promise', 'typ'));

    // Go
    const goHl = createCodeHighlighter('server.go');
    const goLine = 'func handleReq(ctx context.Context) error { return nil }';
    const goSpans = goHl.tokenizeLine(goLine);
    assertCoalesced(goSpans, goLine);
    assert.ok(hasToken(goSpans, 'func', 'kw'));
    assert.ok(hasToken(goSpans, 'handleReq', 'fn'));
    assert.ok(hasToken(goSpans, 'error', 'typ'));
    assert.ok(hasToken(goSpans, 'nil', 'kw'));

    // JSON
    const jsonHl = createCodeHighlighter('config.json');
    const jsonLine = '  "retryCount": 3, "enabled": true, "endpoint": "https://api.example.com"';
    const jsonSpans = jsonHl.tokenizeLine(jsonLine);
    assertCoalesced(jsonSpans, jsonLine);
    assert.ok(hasToken(jsonSpans, '"retryCount"', 'prop'));
    assert.ok(hasToken(jsonSpans, '3', 'num'));
    assert.ok(hasToken(jsonSpans, '"enabled"', 'prop'));
    assert.ok(hasToken(jsonSpans, 'true', 'kw'));
    assert.ok(hasToken(jsonSpans, '"https://api.example.com"', 'str'));

    // Python multi-line triple-quoted string
    const pyHl = createCodeHighlighter('worker.py');
    const py1 = pyHl.tokenizeLine('doc = """first line');
    assertCoalesced(py1, 'doc = """first line');
    assert.ok(hasToken(py1, '"""first line', 'str'));
    const py2 = pyHl.tokenizeLine('second line""" + str(42)');
    assertCoalesced(py2, 'second line""" + str(42)');
    assert.ok(hasToken(py2, 'second line"""', 'str'));
    assert.ok(hasToken(py2, 'str', 'typ'));
    assert.ok(hasToken(py2, '42', 'num'));

    // YAML
    const yamlHl = createCodeHighlighter('deploy.yaml');
    const yamlLine = '  replicas: 3 # production scale';
    const yamlSpans = yamlHl.tokenizeLine(yamlLine);
    assertCoalesced(yamlSpans, yamlLine);
    assert.ok(hasToken(yamlSpans, 'replicas', 'prop'));
    assert.ok(hasToken(yamlSpans, '3', 'num'));
    assert.ok(hasToken(yamlSpans, '# production scale', 'com'));

    // Markdown
    const mdHl = createCodeHighlighter('README.md');
    const mdH = mdHl.tokenizeLine('## Architecture');
    assertCoalesced(mdH, '## Architecture');
    assert.ok(hasToken(mdH, '## Architecture', 'fn'));
    const mdL = mdHl.tokenizeLine('- Run `npm test` for **fast** feedback');
    assertCoalesced(mdL, '- Run `npm test` for **fast** feedback');
    assert.ok(hasToken(mdL, '-', 'num'));
    assert.ok(hasToken(mdL, '`npm test`', 'str'));
    assert.ok(hasToken(mdL, '**fast**', 'kw'));
  });
});

describe('syntaxHighlight: parseAndHighlightDiff', () => {
  it('tracks dual line numbers, switches language across files, and isolates deleted block comments', () => {
    const rawDiff = [
      'diff --git a/src/OrderService.java b/src/OrderService.java',
      'index 1111111..2222222 100644',
      '--- a/src/OrderService.java',
      '+++ b/src/OrderService.java',
      '@@ -10,4 +10,5 @@ public class OrderService {',
      ' public class OrderService {',
      '-    /* old unclosed deleted comment',
      '+    public static final int MAX_SIZE = 100;',
      '+    return findOrder(id);',
      ' }',
      'diff --git a/src/mapper/OrderMapper.xml b/src/mapper/OrderMapper.xml',
      '--- a/src/mapper/OrderMapper.xml',
      '+++ b/src/mapper/OrderMapper.xml',
      '@@ -20,2 +20,3 @@',
      ' <mapper namespace="com.demo.OrderMapper">',
      '+  <select id="findOrder">SELECT * FROM orders WHERE id = #{id}</select>',
      ' </mapper>',
    ].join('\n');

    const parsed = parseAndHighlightDiff(rawDiff);

    // File headers & hunk headers
    assert.equal(parsed[0].kind, 'file');
    assert.equal(parsed[0].filePath, 'src/OrderService.java');
    assert.equal(parsed[4].kind, 'hunk');

    // Line 10 context
    assert.equal(parsed[5].kind, 'ctx');
    assert.equal(parsed[5].oldLine, 10);
    assert.equal(parsed[5].newLine, 10);
    assert.ok(hasToken(parsed[5].tokens || [], 'public', 'kw'));

    // Deleted unclosed comment at oldLine 11
    assert.equal(parsed[6].kind, 'del');
    assert.equal(parsed[6].oldLine, 11);
    assert.equal(parsed[6].newLine, undefined);
    assert.ok((parsed[6].tokens || []).some(t => t.kind === 'com'));

    // Added Java lines at newLine 11 & 12 MUST NOT be corrupted into comments!
    assert.equal(parsed[7].kind, 'add');
    assert.equal(parsed[7].newLine, 11);
    assert.equal(parsed[7].oldLine, undefined);
    assert.ok(hasToken(parsed[7].tokens || [], 'public', 'kw'));
    assert.ok(hasToken(parsed[7].tokens || [], 'MAX_SIZE', 'const'));
    assert.ok(hasToken(parsed[7].tokens || [], '100', 'num'));

    assert.equal(parsed[8].kind, 'add');
    assert.equal(parsed[8].newLine, 12);
    assert.ok(hasToken(parsed[8].tokens || [], 'return', 'kw'));
    assert.ok(hasToken(parsed[8].tokens || [], 'findOrder', 'fn'));

    // Context after add/del: oldLine 12, newLine 13
    assert.equal(parsed[9].kind, 'ctx');
    assert.equal(parsed[9].oldLine, 12);
    assert.equal(parsed[9].newLine, 13);

    // Switched to MyBatis XML file
    const xmlAdd = parsed.find(l => l.filePath === 'src/mapper/OrderMapper.xml' && l.kind === 'add');
    assert.ok(xmlAdd, 'expected added XML line');
    assert.equal(xmlAdd.newLine, 21);
    assert.ok(hasToken(xmlAdd.tokens || [], 'select', 'tag'));
    assert.ok(hasToken(xmlAdd.tokens || [], 'id', 'attr'));
    assert.ok(hasToken(xmlAdd.tokens || [], '#{id}', 'const'));
  });

  it('supports defaultFilePath, === FILE: === headers with stats, and StarHelm L123 / indented-del lines', () => {
    const crDiff = [
      '=== FILE: community-api/src/main/java/AdminRecsysSimilarController.java (+3374 -0) ===',
      '@@ -104,4 +104,5 @@ public class AdminRecsysSimilarController {',
      'L104:  public String resolve(Object error) {',
      '   -     return error.detail() instanceof String ? "old" : null;',
      'L105: +    return error != null ? "new" : null;',
      'L106:  }',
    ].join('\n');
    const crParsed = parseAndHighlightDiff(crDiff, 'AdminRecsysSimilarController.java');
    assert.equal(crParsed[0].kind, 'file');
    assert.equal(crParsed[1].kind, 'hunk');
    // Line 104 context with Java syntax tokens
    assert.equal(crParsed[2].kind, 'ctx');
    assert.equal(crParsed[2].oldLine, 104);
    assert.equal(crParsed[2].newLine, 104);
    assert.ok(hasToken(crParsed[2].tokens || [], 'public', 'kw'));
    assert.ok(hasToken(crParsed[2].tokens || [], 'String', 'typ'));
    // Indented deleted line parsed cleanly as del with oldLine 105 (NOT ctx with reset 104!)
    assert.equal(crParsed[3].kind, 'del');
    assert.equal(crParsed[3].sign, '-');
    assert.equal(crParsed[3].oldLine, 105);
    assert.equal(crParsed[3].newLine, undefined);
    assert.ok(!crParsed[3].code.trimStart().startsWith('-'));
    assert.ok(hasToken(crParsed[3].tokens || [], 'return', 'kw'));
    assert.ok(hasToken(crParsed[3].tokens || [], '"old"', 'str'));
    // Added line 105 with Java syntax tokens
    assert.equal(crParsed[4].kind, 'add');
    assert.equal(crParsed[4].newLine, 105);
    assert.ok(hasToken(crParsed[4].tokens || [], 'return', 'kw'));
    assert.ok(hasToken(crParsed[4].tokens || [], '"new"', 'str'));
    // Context line 106
    assert.equal(crParsed[5].kind, 'ctx');
    assert.equal(crParsed[5].newLine, 106);
  });

  it('supports defaultFilePath, === FILE: === headers, and L123: snippet lines', () => {
    const snippet = [
      '=== FILE: app/service.ts ===',
      'L41:  const oldVal = 1;',
      'L42: -const broken = "a";',
      'L42: +const fixed: number = 42;',
    ].join('\n');

    const parsed = parseAndHighlightDiff(snippet);
    assert.equal(parsed[0].kind, 'file');
    assert.equal(parsed[0].filePath, 'app/service.ts');

    assert.equal(parsed[1].kind, 'ctx');
    assert.equal(parsed[1].oldLine, 41);
    assert.equal(parsed[1].newLine, 41);

    assert.equal(parsed[2].kind, 'del');
    assert.equal(parsed[2].oldLine, 42);
    assert.ok(hasToken(parsed[2].tokens || [], '"a"', 'str'));

    assert.equal(parsed[3].kind, 'add');
    assert.equal(parsed[3].newLine, 42);
    assert.ok(hasToken(parsed[3].tokens || [], 'const', 'kw'));
    assert.ok(hasToken(parsed[3].tokens || [], 'number', 'typ'));
    assert.ok(hasToken(parsed[3].tokens || [], '42', 'num'));
  });
});

describe('syntaxHighlight: Mobile component contracts', () => {
  it('AgentOutputView exports DiffInlineFinding and DiffCodeViewProps with full cross-track contract', () => {
    const src = readMobileFile('src/components/AgentOutputView.tsx');
    assert.match(src, /export interface DiffInlineFinding\s*\{/);
    assert.match(src, /export interface DiffCodeViewProps\s*\{/);
    assert.match(src, /filePath\?:\s*string/);
    assert.match(src, /highlightLine\?:\s*number/);
    assert.match(src, /findingsByLine\?:\s*Record<number,\s*DiffInlineFinding\[\]>/);
    assert.match(src, /onPressLine\?:\s*\(lineNo:\s*number,\s*codeText:\s*string\)\s*=>\s*void/);
    assert.match(src, /onPressFinding\?:\s*\(findingIndex:\s*number\)\s*=>\s*void/);
    assert.match(src, /parseAndHighlightDiff/);
  });

  it('MarkdownView highlights fenced code blocks with header bar & copy button while keeping selectable text', () => {
    const src = readMobileFile('src/components/MarkdownView.tsx');
    assert.match(src, /CodeBlockHeader/);
    assert.match(src, /Clipboard\.setString/);
    assert.match(src, /createCodeHighlighter/);
    assert.match(src, /parseAndHighlightDiff/);
    assert.ok(src.includes('已复制'), 'CodeBlockHeader should display copied state');
  });

  it('FilePreviewModal highlights source code with line numbers and horizontal scroll', () => {
    const src = readMobileFile('src/components/FilePreviewModal.tsx');
    assert.match(src, /createCodeHighlighter/);
    assert.match(src, /getSyntaxTokenColor/);
    assert.match(src, /horizontal\s+nestedScrollEnabled/);
  });
});
