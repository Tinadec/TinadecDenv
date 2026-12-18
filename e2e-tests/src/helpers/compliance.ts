import fs from 'node:fs';
import path from 'node:path';

export interface ComplianceScanOptions {
  repoRoot: string;
  officeRoot: string;
  tinadecUiRoot?: string;
  checkOfficeGitClean?: boolean;
  requireTinadecUi?: boolean;
}

export interface ComplianceViolation {
  rule:
    | 'NO_GPL_AGPL_DEPS'
    | 'NO_TINADEC_MANGER'
    | 'TINADEC_UI_REUSE_AND_SANITIZATION'
    | 'OFFICE_REPO_UNTOUCHED';
  file: string;
  detail: string;
}

export interface ComplianceReport {
  passed: boolean;
  violations: ComplianceViolation[];
  checkedFiles: number;
  tinadecUiReuseVerified: boolean;
  officeGitClean: boolean;
}

export interface PackageLicenseInfo {
  name: string;
  version: string;
  license: string;
  path: string;
}

const FORBIDDEN_PRODUCT_TOKEN = ['tinadec', 'manger'].join('');
const SKIP_DIRS = new Set([
  '.git',
  'node_modules',
  '.e2e-tmp',
  'dist',
  'bin',
  'obj',
  'playwright-report',
  'test-results',
  'artifacts',
]);

const TEXT_EXTENSIONS = new Set([
  '.ts',
  '.tsx',
  '.js',
  '.jsx',
  '.mjs',
  '.cjs',
  '.vue',
  '.go',
  '.cs',
  '.csproj',
  '.props',
  '.json',
  '.mod',
  '.sum',
  '.lock',
  '.yml',
  '.yaml',
  '.toml',
  '.md',
  '.txt',
  '.html',
  '.css',
  '.nsi',
  '.nsh',
  '.ps1',
  '.sh',
  '.sql',
]);

function stripBalancedOuterParens(expr: string): string {
  let s = expr.trim();
  while (s.startsWith('(') && s.endsWith(')')) {
    let depth = 0;
    let wrapsAll = true;
    for (let i = 0; i < s.length; i++) {
      const ch = s[i]!;
      if (ch === '(') depth++;
      else if (ch === ')') {
        depth--;
        if (depth === 0 && i < s.length - 1) {
          wrapsAll = false;
          break;
        }
      }
    }
    if (!wrapsAll || depth !== 0) break;
    s = s.slice(1, -1).trim();
  }
  return s;
}

function splitTopLevelSpdxOr(expr: string): string[] {
  const s = stripBalancedOuterParens(expr);
  const parts: string[] = [];
  let depth = 0;
  let start = 0;
  for (let i = 0; i < s.length; i++) {
    const ch = s[i]!;
    if (ch === '(') {
      depth++;
    } else if (ch === ')') {
      depth = Math.max(0, depth - 1);
    } else if (depth === 0 && /^\s+OR\s+/.test(s.slice(i))) {
      const m = /^\s+OR\s+/.exec(s.slice(i))!;
      parts.push(s.slice(start, i).trim());
      i += m[0].length - 1;
      start = i + 1;
    }
  }
  parts.push(s.slice(start).trim());
  return parts.filter(Boolean);
}

function hasCopyleftToken(clause: string): boolean {
  const normalized = stripBalancedOuterParens(clause);
  if (!normalized || normalized === 'LicenseRef-Proprietary' || normalized === 'LicenseRef-TinadecDenv-OpenSource-1.0') return false;
  if (
    /\bA?GPL(?:(?:v|[-_\s]?)[0-9]+(?:\.[0-9]+)*(?:-only|-or-later|\+)?)?(?=$|[\s,;)\]"'+<])/i.test(
      normalized,
    )
  ) {
    return true;
  }
  if (/GNU\s+(?:AFFERO\s+)?GENERAL\s+PUBLIC\s+LICENSE/i.test(normalized)) {
    return true;
  }
  return false;
}

function isCopyleftLicenseExpression(rawLicense: unknown): string | null {
  if (!rawLicense) return null;
  let text = '';
  if (typeof rawLicense === 'string') {
    text = rawLicense;
  } else if (Array.isArray(rawLicense)) {
    text = rawLicense
      .map((item) =>
        typeof item === 'string'
          ? item
          : item && typeof item === 'object' && 'type' in item
            ? String((item as Record<string, unknown>).type)
            : '',
      )
      .join(' ');
  } else if (typeof rawLicense === 'object' && 'type' in rawLicense) {
    text = String((rawLicense as Record<string, unknown>).type);
  }
  const normalized = text.trim();
  if (!normalized || normalized === 'LicenseRef-Proprietary' || normalized === 'LicenseRef-TinadecDenv-OpenSource-1.0') return null;

  // Respect valid SPDX disjunctive dual-licenses (e.g., `EPL-2.0 OR GPL-3.0-or-later`):
  // if at least one top-level `OR` alternative is non-GPL/non-AGPL, the licensee may
  // elect that alternative and the dependency is not copyleft-only.
  const orBranches = splitTopLevelSpdxOr(normalized);
  if (orBranches.length > 1) {
    const allCopyleft = orBranches.every((branch) => hasCopyleftToken(branch));
    return allCopyleft ? normalized : null;
  }

  return hasCopyleftToken(normalized) ? normalized : null;
}

function isCopyleftLicenseUrl(raw: unknown): string | null {
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const expr = isCopyleftLicenseExpression(trimmed);
  if (expr) return expr;
  if (
    /https?:\/\/[^\s"'<>]*\bgnu\.org\/licenses\/(?:old-licenses\/)?a?gpl(?:[-_v]?[0-9]+(?:[._-][0-9]+)*)?(?:-only|-or-later|\+)?(?:[./?#]|$)/i.test(
      trimmed,
    ) ||
    /https?:\/\/[^\s"'<>]*[/_-]a?gpl(?:[-_v]?[0-9]+(?:[._-][0-9]+)*)?(?:-only|-or-later|\+)?(?:[./?#]|$)/i.test(
      trimmed,
    )
  ) {
    return trimmed;
  }
  return null;
}

function isCopyleftPackageIdentifier(pkgName: string): boolean {
  return /(?:^|[\/._-])a?gpl(?:v?[0-9.]+)?(?=$|[\/._\s-])/i.test(pkgName);
}

function hasForbiddenControlTokens(text: string): boolean {
  return /\b(?:import|require|from|export)\b/i.test(text) || text.includes(';');
}

function parseBalancedParen(str: string, openIdx: number): { inner: string; closeIdx: number } | null {
  if (str[openIdx] !== '(') return null;
  let depth = 0;
  let inSingle = false;
  let inDouble = false;
  let inBacktick = false;
  let escaped = false;
  for (let i = openIdx; i < str.length; i++) {
    const ch = str[i]!;
    if (escaped) {
      escaped = false;
      continue;
    }
    if ((inSingle || inDouble || inBacktick) && ch === '\\') {
      escaped = true;
      continue;
    }
    if (!inDouble && !inBacktick && ch === "'") {
      inSingle = !inSingle;
      continue;
    }
    if (!inSingle && !inBacktick && ch === '"') {
      inDouble = !inDouble;
      continue;
    }
    if (!inSingle && !inDouble && ch === '`') {
      inBacktick = !inBacktick;
      continue;
    }
    if (!inSingle && !inDouble && !inBacktick) {
      if (ch === '(') {
        depth++;
      } else if (ch === ')') {
        depth--;
        if (depth === 0) {
          return { inner: str.slice(openIdx + 1, i), closeIdx: i };
        }
      }
    }
  }
  return null;
}

function isPlainStringLiteral(raw: string): boolean {
  const s = raw.trim();
  if (s.length < 2) return false;
  const quote = s[0]!;
  if (quote !== "'" && quote !== '"' && quote !== '`') return false;
  if (s[s.length - 1] !== quote) return false;
  let escaped = false;
  for (let i = 1; i < s.length - 1; i++) {
    const ch = s[i]!;
    if (escaped) {
      escaped = false;
      continue;
    }
    if (ch === '\\') {
      escaped = true;
      continue;
    }
    if (ch === quote) {
      // Unescaped quote before the end -> concatenated/multiple literals
      return false;
    }
    if (quote === '`' && ch === '$' && s[i + 1] === '{') {
      // Disallow template interpolation inside backticks
      return false;
    }
  }
  return !escaped;
}

function stripTrailingLineComment(line: string): string {
  let inSingle = false;
  let inDouble = false;
  let inBacktick = false;
  let escaped = false;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i]!;
    if (escaped) {
      escaped = false;
      continue;
    }
    if (ch === '\\') {
      escaped = true;
      continue;
    }
    if (!inDouble && !inBacktick && ch === "'") {
      inSingle = !inSingle;
      continue;
    }
    if (!inSingle && !inBacktick && ch === '"') {
      inDouble = !inDouble;
      continue;
    }
    if (!inSingle && !inDouble && ch === '`') {
      inBacktick = !inBacktick;
      continue;
    }
    if (!inSingle && !inDouble && !inBacktick) {
      if (ch === '/' && line[i + 1] === '/') {
        return line.slice(0, i);
      }
      if (ch === '/' && line[i + 1] === '*') {
        const end = line.indexOf('*/', i + 2);
        if (end >= 0) {
          line = line.slice(0, i) + line.slice(end + 2);
          i--;
        } else {
          return line.slice(0, i);
        }
      }
    }
  }
  return line;
}

function isSafeNegativeAssertionLine(rawLine: string): boolean {
  const codePart = stripTrailingLineComment(rawLine).trim();
  if (!codePart) return false;
  if (!codePart.toLowerCase().includes(FORBIDDEN_PRODUCT_TOKEN)) {
    // Token only appeared in a comment on a code line (e.g. `import ... // must not ...`)
    return false;
  }
  // Never exempt lines with imports, requires, exports, or module syntax
  if (/\b(?:import|require|from|export)\b/i.test(codePart)) {
    return false;
  }
  // Allow at most one trailing ';' at end-of-line after closing paren
  const stmt = codePart.replace(/;\s*$/, '');
  if (stmt.includes(';')) {
    return false;
  }

  // Allow pure negative assertion statements like expect(x.toLowerCase()).not.toContain("<token>")
  const expectMatch = stmt.match(/^expect\s*\(/i);
  if (expectMatch) {
    const openIdx = stmt.indexOf('(');
    const subjectParsed = parseBalancedParen(stmt, openIdx);
    if (subjectParsed) {
      const subject = subjectParsed.inner;
      if (
        !subject.toLowerCase().includes(FORBIDDEN_PRODUCT_TOKEN) &&
        !hasForbiddenControlTokens(subject)
      ) {
        const afterSubject = stmt.slice(subjectParsed.closeIdx + 1);
        const matcherMatch = afterSubject.match(
          /^\s*\.not\.(?:toContain|toMatch|toBe|toEqual)\s*\(/i,
        );
        if (matcherMatch) {
          const matcherOpenIdx = afterSubject.indexOf('(');
          const argParsed = parseBalancedParen(afterSubject, matcherOpenIdx);
          if (argParsed) {
            const trailing = afterSubject.slice(argParsed.closeIdx + 1).trim();
            if (trailing === '' && isPlainStringLiteral(argParsed.inner)) {
              return true;
            }
          }
        }
      }
    }
    return false;
  }

  // Allow test/it/describe title lines where the forbidden token appears ONLY inside a plain title string literal
  const titleMatch = stmt.match(
    /^(?:test|it|describe)\s*\(\s*(['"`])((?:\\.|(?!\1).)*)\1\s*,(.*)$/i,
  );
  if (titleMatch) {
    const titleLiteral = `${titleMatch[1]}${titleMatch[2]}${titleMatch[1]}`;
    const rest = titleMatch[3] ?? '';
    if (
      isPlainStringLiteral(titleLiteral) &&
      !rest.toLowerCase().includes(FORBIDDEN_PRODUCT_TOKEN) &&
      !hasForbiddenControlTokens(rest)
    ) {
      return true;
    }
  }
  return false;
}

function hasCopyleftHeader(content: string): string | null {
  const head = content.slice(0, 4096);
  const spdxMatch = head.match(/SPDX-License-Identifier:\s*([^\r\n*]+)/i);
  if (spdxMatch?.[1]) {
    const flagged = isCopyleftLicenseExpression(spdxMatch[1]);
    if (flagged) return `SPDX-License-Identifier: ${flagged}`;
  }
  if (/GNU\s+(?:AFFERO\s+)?GENERAL\s+PUBLIC\s+LICENSE/i.test(head)) {
    return 'GNU (Affero) General Public License header detected';
  }
  return null;
}

function walkRepoFiles(rootDir: string): string[] {
  const out: string[] = [];
  if (!fs.existsSync(rootDir)) return out;
  const stack = [rootDir];
  while (stack.length > 0) {
    const current = stack.pop()!;
    let entries: fs.Dirent[];
    try {
      entries = fs.readdirSync(current, { withFileTypes: true });
    } catch {
      continue;
    }
    for (const entry of entries) {
      const fullPath = path.join(current, entry.name);
      if (entry.isDirectory()) {
        if (!SKIP_DIRS.has(entry.name)) {
          stack.push(fullPath);
        }
        continue;
      }
      if (!entry.isFile()) continue;
      const ext = path.extname(entry.name).toLowerCase();
      if (TEXT_EXTENSIONS.has(ext) || entry.name.startsWith('LICENSE') || entry.name === 'go.mod') {
        out.push(fullPath);
      }
    }
  }
  return out;
}

export async function scanPackageTreeLicenses(dir: string): Promise<PackageLicenseInfo[]> {
  const results: PackageLicenseInfo[] = [];
  const nodeModulesDir = path.join(dir, 'node_modules');
  if (!fs.existsSync(nodeModulesDir)) return results;

  const stack = [nodeModulesDir];
  const scannedDirs = new Set<string>();
  const recorded = new Set<string>();
  while (stack.length > 0) {
    const current = stack.pop()!;
    let entries: fs.Dirent[];
    try {
      entries = fs.readdirSync(current, { withFileTypes: true });
    } catch {
      continue;
    }
    for (const entry of entries) {
      if (entry.name === '.bin' || entry.name === '.cache') continue;
      const full = path.join(current, entry.name);
      // Bun installs an isolated layout: node_modules/<pkg> is a symlink into
      // node_modules/.bun/<pkg>@<ver>/node_modules/<pkg>. Dirent.isDirectory()
      // is false for those, so resolve the link before deciding.
      let packageDir = full;
      if (entry.isSymbolicLink()) {
        try {
          packageDir = fs.realpathSync(full);
          if (!fs.statSync(packageDir).isDirectory()) continue;
        } catch {
          continue;
        }
      } else if (!entry.isDirectory()) {
        continue;
      }
      if (entry.name.startsWith('@')) {
        stack.push(full);
        continue;
      }
      const pkgJsonPath = path.join(packageDir, 'package.json');
      if (fs.existsSync(pkgJsonPath) && !recorded.has(pkgJsonPath)) {
        try {
          const pkg = JSON.parse(fs.readFileSync(pkgJsonPath, 'utf8')) as Record<string, unknown>;
          const licenseRaw = pkg.license ?? pkg.licenses ?? 'UNSPECIFIED';
          const license =
            typeof licenseRaw === 'string' ? licenseRaw : JSON.stringify(licenseRaw);
          recorded.add(pkgJsonPath);
          results.push({
            name: String(pkg.name || entry.name),
            version: String(pkg.version || '0.0.0'),
            license,
            path: pkgJsonPath,
          });
        } catch {
          // ignore malformed third-party package.json
        }
      }
      // A symlinked store entry keeps its dependencies beside it, in the
      // node_modules directory the link resolves into.
      const nestedDirs = [path.join(packageDir, 'node_modules')];
      if (packageDir !== full) nestedDirs.push(path.dirname(packageDir));
      for (const nested of nestedDirs) {
        if (fs.existsSync(nested) && !scannedDirs.has(nested)) {
          scannedDirs.add(nested);
          stack.push(nested);
        }
      }
    }
  }
  return results;
}

export async function scanClosedSourceCompliance(
  opts: ComplianceScanOptions,
): Promise<ComplianceReport> {
  const violations: ComplianceViolation[] = [];
  const files = walkRepoFiles(opts.repoRoot);
  let checkedFiles = 0;

  for (const filePath of files) {
    checkedFiles += 1;
    const rel = path.relative(opts.repoRoot, filePath);
    let content = '';
    try {
      content = fs.readFileSync(filePath, 'utf8');
    } catch {
      continue;
    }

    if (content.toLowerCase().includes(FORBIDDEN_PRODUCT_TOKEN)) {
      const isTestFile = /\.(test|spec)\.[cm]?[jt]sx?$/i.test(filePath) || /_test\.go$/i.test(filePath);
      const offendingLines = content
        .split(/\r?\n/)
        .filter((line) => line.toLowerCase().includes(FORBIDDEN_PRODUCT_TOKEN));
      const onlyNegativeAssertions =
        isTestFile &&
        offendingLines.length > 0 &&
        offendingLines.every((line) => isSafeNegativeAssertionLine(line));
      if (!onlyNegativeAssertions) {
        violations.push({
          rule: 'NO_TINADEC_MANGER',
          file: rel,
          detail: 'Forbidden legacy product reference detected',
        });
      }
    }

    const baseName = path.basename(filePath);
    const extName = path.extname(filePath).toLowerCase();
    if (baseName === 'package.json') {
      try {
        const pkg = JSON.parse(content) as Record<string, unknown>;
        const badLic = isCopyleftLicenseExpression(pkg.license ?? pkg.licenses);
        if (badLic) {
          violations.push({
            rule: 'NO_GPL_AGPL_DEPS',
            file: rel,
            detail: `Forbidden copyleft package license: ${badLic}`,
          });
        }
        for (const section of [
          'dependencies',
          'devDependencies',
          'optionalDependencies',
          'peerDependencies',
        ]) {
          const deps = pkg[section];
          if (deps && typeof deps === 'object' && !Array.isArray(deps)) {
            for (const [depName, depSpec] of Object.entries(deps as Record<string, unknown>)) {
              const badDepLic =
                isCopyleftLicenseExpression(depSpec) ??
                (isCopyleftPackageIdentifier(depName) ? depName : null);
              if (badDepLic) {
                violations.push({
                  rule: 'NO_GPL_AGPL_DEPS',
                  file: rel,
                  detail: `Forbidden copyleft declaration in ${section} (${depName}: ${String(depSpec)})`,
                });
              }
            }
          }
        }
      } catch {
        // ignore invalid json
      }
    } else if (baseName === 'bun.lock') {
      const cleaned = content.replace(/,\s*([}\]])/g, '$1');
      try {
        const lock = JSON.parse(cleaned) as { packages?: Record<string, unknown> };
        if (lock.packages && typeof lock.packages === 'object') {
          for (const [pkgKey, meta] of Object.entries(lock.packages)) {
            if (isCopyleftPackageIdentifier(pkgKey)) {
              violations.push({
                rule: 'NO_GPL_AGPL_DEPS',
                file: rel,
                detail: `Forbidden copyleft package in bun.lock: ${pkgKey}`,
              });
            }
            const metaText = JSON.stringify(meta);
            const badMeta = isCopyleftLicenseExpression(metaText);
            if (badMeta) {
              violations.push({
                rule: 'NO_GPL_AGPL_DEPS',
                file: rel,
                detail: `Forbidden copyleft metadata in bun.lock for ${pkgKey}: ${badMeta}`,
              });
            }
          }
        }
      } catch {
        // Fallback line scan if JSONC parse fails
        for (const line of content.split(/\r?\n/)) {
          const bad = isCopyleftLicenseExpression(line);
          if (bad) {
            violations.push({
              rule: 'NO_GPL_AGPL_DEPS',
              file: rel,
              detail: `Copyleft reference in bun.lock: ${bad}`,
            });
          }
        }
      }
    } else if (baseName === 'go.mod') {
      for (const line of content.split(/\r?\n/)) {
        const trimmed = line.trim();
        if (!trimmed) continue;
        const commentIdx = trimmed.indexOf('//');
        const modPart = commentIdx >= 0 ? trimmed.slice(0, commentIdx) : trimmed;
        const commentPart = commentIdx >= 0 ? trimmed.slice(commentIdx + 2) : '';
        const badComment = isCopyleftLicenseExpression(commentPart);
        if (badComment) {
          violations.push({
            rule: 'NO_GPL_AGPL_DEPS',
            file: rel,
            detail: `Copyleft license comment in go.mod: ${badComment}`,
          });
        }
        const badMod = modPart
          .split(/\s+/)
          .find((tok) => tok.includes('/') && isCopyleftPackageIdentifier(tok));
        if (badMod) {
          violations.push({
            rule: 'NO_GPL_AGPL_DEPS',
            file: rel,
            detail: `Copyleft Go module reference in go.mod: ${badMod}`,
          });
        }
      }
    } else if (extName === '.csproj') {
      const licExprMatches = content.matchAll(
        /<(PackageLicenseExpression|PackageLicense|PackageLicenseUrl|License)\b[^>]*>([^<]+)<\/\1>/gi,
      );
      for (const m of licExprMatches) {
        const tag = m[1] ?? '';
        const val = m[2] ?? '';
        const bad =
          tag.toLowerCase() === 'packagelicenseurl'
            ? isCopyleftLicenseUrl(val)
            : isCopyleftLicenseExpression(val);
        if (bad) {
          violations.push({
            rule: 'NO_GPL_AGPL_DEPS',
            file: rel,
            detail: `Forbidden copyleft .csproj ${tag}: ${bad}`,
          });
        }
      }
      const pkgRefMatches = content.matchAll(/<PackageReference\b[^>]*Include=["']([^"']+)["'][^>]*>/gi);
      for (const m of pkgRefMatches) {
        if (m[1] && isCopyleftPackageIdentifier(m[1])) {
          violations.push({
            rule: 'NO_GPL_AGPL_DEPS',
            file: rel,
            detail: `Forbidden copyleft NuGet PackageReference: ${m[1]}`,
          });
        }
      }
      const xmlComments = content.matchAll(/<!--([\s\S]*?)-->/g);
      for (const m of xmlComments) {
        const bad = isCopyleftLicenseExpression(m[1]);
        if (bad) {
          violations.push({
            rule: 'NO_GPL_AGPL_DEPS',
            file: rel,
            detail: `Copyleft license reference in .csproj comment: ${bad}`,
          });
        }
      }
    } else if (baseName === 'packages.lock.json') {
      try {
        const lockJson = JSON.parse(content) as {
          dependencies?: Record<string, Record<string, Record<string, unknown>>>;
        };
        if (lockJson.dependencies && typeof lockJson.dependencies === 'object') {
          for (const tfmDeps of Object.values(lockJson.dependencies)) {
            if (!tfmDeps || typeof tfmDeps !== 'object') continue;
            for (const [pkgName, info] of Object.entries(tfmDeps)) {
              const badPkg = isCopyleftPackageIdentifier(pkgName)
                ? pkgName
                : isCopyleftLicenseExpression(
                    info && typeof info === 'object' ? (info as Record<string, unknown>).license : undefined,
                  );
              if (badPkg) {
                violations.push({
                  rule: 'NO_GPL_AGPL_DEPS',
                  file: rel,
                  detail: `Forbidden copyleft dependency in packages.lock.json: ${pkgName}`,
                });
              }
            }
          }
        }
      } catch {
        // ignore invalid json
      }
    } else if (!baseName.startsWith('LICENSE')) {
      const headerViolation = hasCopyleftHeader(content);
      if (headerViolation) {
        violations.push({
          rule: 'NO_GPL_AGPL_DEPS',
          file: rel,
          detail: headerViolation,
        });
      }
    }

    // Check installed node_modules alongside any package.json
    if (baseName === 'package.json') {
      const pkgDir = path.dirname(filePath);
      const installed = await scanPackageTreeLicenses(pkgDir);
      for (const dep of installed) {
        const bad = isCopyleftLicenseExpression(dep.license);
        if (bad) {
          violations.push({
            rule: 'NO_GPL_AGPL_DEPS',
            file: path.relative(opts.repoRoot, dep.path),
            detail: `Installed dependency ${dep.name}@${dep.version} uses copyleft license '${bad}'`,
          });
        }
      }
    }
  }

  // Rule 3: TinadecUI reuse & license sanitization
  let tinadecUiReuseVerified = false;
  const tinadecUiDir = path.join(opts.repoRoot, 'packages', 'tinadec-ui');
  const tinadecUiPkg = path.join(tinadecUiDir, 'package.json');
  const ALLOWED_DENV_LICENSES = new Set([
    'LicenseRef-TinadecDenv-OpenSource-1.0',
    'LicenseRef-Proprietary',
  ]);
  if (fs.existsSync(tinadecUiDir) || opts.requireTinadecUi) {
    if (!fs.existsSync(tinadecUiPkg)) {
      violations.push({
        rule: 'TINADEC_UI_REUSE_AND_SANITIZATION',
        file: path.relative(opts.repoRoot, tinadecUiPkg),
        detail: 'Missing packages/tinadec-ui/package.json reuse package',
      });
    } else {
      try {
        const pkg = JSON.parse(fs.readFileSync(tinadecUiPkg, 'utf8')) as Record<string, unknown>;
        if (!ALLOWED_DENV_LICENSES.has(String(pkg.license))) {
          violations.push({
            rule: 'TINADEC_UI_REUSE_AND_SANITIZATION',
            file: path.relative(opts.repoRoot, tinadecUiPkg),
            detail: `Expected "license": "LicenseRef-TinadecDenv-OpenSource-1.0", got "${String(pkg.license)}"`,
          });
        } else {
          tinadecUiReuseVerified = true;
        }
      } catch (err) {
        violations.push({
          rule: 'TINADEC_UI_REUSE_AND_SANITIZATION',
          file: path.relative(opts.repoRoot, tinadecUiPkg),
          detail: `Failed to parse tinadec-ui package.json: ${String(err)}`,
        });
      }
    }
  }

  // Rule 4: TinadecOffice git cleanliness
  let officeGitClean = true;
  if (opts.checkOfficeGitClean !== false && fs.existsSync(opts.officeRoot)) {
    const proc = Bun.spawn(['git', '-C', opts.officeRoot, 'status', '--porcelain'], {
      stdout: 'pipe',
      stderr: 'pipe',
    });
    const [stdout, stderr, code] = await Promise.all([
      new Response(proc.stdout).text(),
      new Response(proc.stderr).text(),
      proc.exited,
    ]);
    if (code !== 0 || stdout.trim().length > 0) {
      officeGitClean = false;
      violations.push({
        rule: 'OFFICE_REPO_UNTOUCHED',
        file: opts.officeRoot,
        detail:
          code !== 0
            ? `git status failed (${code}): ${stderr.trim()}`
            : `TinadecOffice git tree is dirty:\n${stdout.trim()}`,
      });
    }
  }

  return {
    passed: violations.length === 0,
    violations,
    checkedFiles,
    tinadecUiReuseVerified,
    officeGitClean,
  };
}
