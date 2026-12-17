// Checks the built docs site (docs/.vitepress/dist): run `bun run docs:build` first.
//
//   bun run docs:check            links, anchors, redirects, and the URL list
//   bun run docs:check --update   also rewrite docs/urls.txt (only when no URL was lost)
//
// 1. Every internal <a href> points at a page in dist and, with a #fragment,
//    at an id on that page.
// 2. docs/urls.txt lists every published page and heading anchor. Added URLs
//    fail until you run --update. A removed page fails unless docs/redirects.json
//    maps it. A removed anchor always fails: keep it alive with an alias
//    (<a id="old-id"></a>) next to the renamed heading.
// 3. Every docs/redirects.json entry has a stub page in dist and a live target.
// 4. Cross-links: public names in Learn, quick starts and Guides link to their
//    Reference entry, and every Reference H2 links into Learn (see below).
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const root = join(import.meta.dir, "..");
const dist = join(root, "docs/.vitepress/dist");
const urlsFile = join(root, "docs/urls.txt");
const redirectsFile = join(root, "docs/redirects.json");
const BASE = "/wayfindr/"; // keep in step with `base` in docs/.vitepress/config.mts
const ORIGIN = "http://docs.test";
const STUB_MARKER = 'name="wayfindr-redirect"'; // written by buildEnd in config.mts
const update = process.argv.includes("--update");
const errors: string[] = [];

if (!existsSync(join(dist, "index.html"))) {
  console.error("docs/.vitepress/dist is missing: run `bun run docs:build` first");
  process.exit(1);
}

function htmlFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory()
      ? htmlFiles(join(dir, e.name))
      : e.name.endsWith(".html")
        ? [join(dir, e.name)]
        : [],
  );
}

// dist/guide/quick-start.html -> /guide/quick-start; dist/guide/access/index.html -> /guide/access/
function route(file: string): string {
  const rel = file.slice(dist.length).replaceAll("\\", "/");
  if (rel.endsWith("/index.html")) return rel.slice(0, -"index.html".length);
  return rel.slice(0, -".html".length);
}

const decode = (s: string) =>
  s.replaceAll("&amp;", "&").replaceAll("&quot;", '"').replaceAll("&#39;", "'");

interface Page {
  html: string;
  ids: Set<string>; // every id, for link targets
  anchors: Set<string>; // heading ids and <a id> aliases, for the URL list
}
const pages = new Map<string, Page>();
const stubs = new Set<string>();

for (const file of htmlFiles(dist)) {
  const r = route(file);
  if (r === "/404") continue;
  const raw = readFileSync(file, "utf8");
  if (raw.includes(STUB_MARKER)) {
    stubs.add(r);
    continue;
  }
  const html = raw.replace(/<script\b[\s\S]*?<\/script>/g, "");
  const ids = new Set<string>();
  for (const m of html.matchAll(/\sid="([^"]*)"/g)) ids.add(decode(m[1]!));
  const anchors = new Set<string>();
  for (const m of html.matchAll(/<h[1-6]\b[^>]*?\sid="([^"]*)"/g)) anchors.add(decode(m[1]!));
  for (const m of html.matchAll(/<a\s[^>]*?\bid="([^"]*)"/g)) anchors.add(decode(m[1]!));
  pages.set(r, { html, ids, anchors });
}

function lookup(path: string): Page | undefined {
  let p = path.endsWith(".html") ? path.slice(0, -".html".length) : path;
  if (p.endsWith("/index")) p = p.slice(0, -"index".length);
  return pages.get(p) ?? pages.get(p.endsWith("/") ? p.slice(0, -1) : p + "/");
}

// 1. links and anchors
for (const [r, page] of pages) {
  const seen = new Set<string>();
  for (const m of page.html.matchAll(/<a\s[^>]*?\bhref="([^"]*)"/g)) {
    const href = decode(m[1]!);
    if (seen.has(href)) continue;
    seen.add(href);
    const reason = checkHref(href, r);
    if (reason) errors.push(`${r} -> ${href}: ${reason}`);
  }
}

function checkHref(href: string, from: string): string | undefined {
  let u: URL;
  try {
    u = new URL(href, ORIGIN + BASE + from.slice(1));
  } catch {
    return "malformed URL";
  }
  if (u.origin !== ORIGIN) return; // external, mailto:, protocol-relative
  if (!u.pathname.startsWith(BASE)) return `outside the site base ${BASE}`;
  const path = decodeURIComponent(u.pathname.slice(BASE.length - 1));
  if (/\.(md|txt)$/.test(path)) return; // llms.txt and the Markdown copies
  if (/\.[a-z0-9]+$/i.test(path) && !path.endsWith(".html")) {
    return existsSync(join(dist, path)) ? undefined : "file not found in dist";
  }
  const target = lookup(path);
  if (!target) return "page not found";
  const frag = decodeURIComponent(u.hash.slice(1));
  if (frag && frag !== "top" && !target.ids.has(frag)) return `no element with id "${frag}"`;
}

// 3. redirects
let redirects: Record<string, string> = {};
try {
  redirects = JSON.parse(readFileSync(redirectsFile, "utf8"));
} catch (e) {
  errors.push(`docs/redirects.json: ${e}`);
}
for (const [from, to] of Object.entries(redirects)) {
  const where = `redirect ${from} -> ${to}`;
  if (!from.startsWith("/") || from.includes("#") || from.endsWith(".html")) {
    errors.push(`${where}: the old path must start with "/" and have no #fragment or .html`);
    continue;
  }
  if (lookup(from)) errors.push(`${where}: ${from} is still a live page; remove the entry or the page`);
  if (!stubs.has(from)) errors.push(`${where}: no redirect stub in dist (is buildEnd in config.mts wired up?)`);
  const [path = "", frag] = to.split("#");
  const target = path.startsWith("/") ? lookup(path) : undefined;
  if (!target) errors.push(`${where}: target page not found`);
  else if (frag && !target.ids.has(frag)) errors.push(`${where}: no element with id "${frag}" on the target`);
}
for (const s of stubs) {
  if (!(s in redirects)) errors.push(`dist has a stale redirect stub for ${s}: it is not in docs/redirects.json (rebuild)`);
}

// 2. the URL list
const current = [...pages].flatMap(([r, p]) => [r, ...[...p.anchors].map((a) => `${r}#${a}`)]).sort();
const listed = existsSync(urlsFile)
  ? readFileSync(urlsFile, "utf8").split("\n").filter(Boolean)
  : [];
const have = new Set(current);
const had = new Set(listed);
const added = current.filter((u) => !had.has(u));
const removed = listed.filter((u) => !have.has(u));
const removedPages = new Set(removed.filter((u) => !u.includes("#")));

const lost: string[] = []; // removals nothing excuses
for (const u of removed) {
  const [page = "", anchor] = u.split("#");
  if (anchor === undefined) {
    if (!(page in redirects)) lost.push(`${u}  (page removed: add it to docs/redirects.json)`);
  } else if (!removedPages.has(page)) {
    lost.push(`${u}  (anchor removed: add <a id="${anchor}"></a> beside the renamed heading)`);
  }
}
errors.push(...lost.map((l) => `lost URL ${l}`));

if (update) {
  if (lost.length === 0) {
    writeFileSync(urlsFile, current.join("\n") + "\n");
    console.log(`docs/urls.txt updated: ${current.length} URLs (+${added.length} -${removed.length})`);
  } else {
    console.error("docs/urls.txt not updated: fix the lost URLs first");
  }
} else if (added.length || removed.length) {
  for (const u of added) errors.push(`URL added, not in docs/urls.txt: ${u}`);
  for (const u of removed) {
    const page = u.split("#")[0]!;
    if (page in redirects) errors.push(`URL removed (redirected), still in docs/urls.txt: ${u}`);
  }
  errors.push("docs/urls.txt is out of date: run bun run docs:check --update");
}

// 4. cross-links
//
// In Learn, the quick starts and the Guides, every inline-code mention of a
// public name links to its Reference entry. The names come from the
// Reference pages themselves, so there is no second list to keep:
//   - `wayfindr <command>`: the `wayfindr …` headings of /reference/cli
//   - `search_tools`, `call_tool`: the headings of /reference/meta-tools
//   - `[table]` and dotted keys such as `server.public_url`: the headings of
//     /reference/configuration (a dotted key counts only when its first part
//     is a top-level table, so qualified tool names are not mistaken for keys)
//   - `WAYFINDR_*` on /reference/paths-and-environment, `wayfindr.*` metrics
//     on /reference/metrics
// Bare one-word keys (`url`, `tools`) are too common to tell apart from prose
// and are not checked. Every H2 of a Reference page links into /learn/.
const stripTags = (s: string) => decode(s.replace(/<[^>]+>/g, ""));
const headingCode = (page: string) =>
  [...(pages.get(page)?.html ?? "").matchAll(/<h[1-6]\b[^>]*>([\s\S]*?)<\/h[1-6]>/g)].flatMap((h) =>
    [...h[1]!.matchAll(/<code>([\s\S]*?)<\/code>/g)].map((c) => stripTags(c[1]!)),
  );
const codeSpans = (page: string) =>
  [...(pages.get(page)?.html ?? "").matchAll(/<code>([\s\S]*?)<\/code>/g)].map((c) => stripTags(c[1]!));

const commands = headingCode("/reference/cli")
  .filter((t) => t.startsWith("wayfindr "))
  .map((t) => t.replace(/\s+[<[-].*$/, "").trim());
const metaTools = new Set(headingCode("/reference/meta-tools").filter((t) => /^[a-z_]+$/.test(t)));
const configHeads = headingCode("/reference/configuration");
const configTables = new Set(configHeads.filter((t) => t.startsWith("[")));
const configKeys = new Set(configHeads.filter((t) => !t.startsWith("[")).flatMap((t) => t.split(/ and |, /)));
const topTables = new Set([...configTables].map((t) => t.slice(1).split(/[.\]]/)[0]!));
const envVars = new Set(codeSpans("/reference/paths-and-environment").filter((t) => /^WAYFINDR_[A-Z0-9_]+$/.test(t)));
const metrics = new Set(codeSpans("/reference/metrics").filter((t) => /^wayfindr\.[a-z_.]+$/.test(t)));

function isExport(t: string): boolean {
  if (metaTools.has(t) || envVars.has(t) || metrics.has(t)) return true;
  if (t.startsWith("wayfindr ")) return commands.some((c) => t === c || t.startsWith(c + " "));
  if (/^\[[a-z_.<>]+\]$/.test(t)) return configTables.has(t);
  const parts = t.split(".");
  return /^[a-z_]+(\.[a-z_<>]+)+$/.test(t) && topTables.has(parts[0]!) && configKeys.has(parts.at(-1)!);
}

const unlinked: string[] = [];
for (const [r, page] of pages) {
  if (!/^\/(learn|guide|quick-start)\//.test(r)) continue;
  const prose = page.html
    .replace(/<pre\b[\s\S]*?<\/pre>/g, "")
    .replace(/<h[1-6]\b[\s\S]*?<\/h[1-6]>/g, "")
    .replace(/<a\s[\s\S]*?<\/a>/g, "");
  const seen = new Set<string>();
  for (const m of prose.matchAll(/<code>([\s\S]*?)<\/code>/g)) {
    const t = stripTags(m[1]!).trim();
    if (isExport(t) && !seen.has(t)) {
      seen.add(t);
      unlinked.push(`${r}: \`${t}\` is not linked to its Reference entry`);
    }
  }
}
for (const [r, page] of pages) {
  if (!r.startsWith("/reference/")) continue;
  // Content headings carry an id; the sidebar's group titles are <h2>s too.
  const sections = page.html.split(/(?=<h2\b[^>]*\sid=)/).slice(1);
  for (const s of sections) {
    const title = stripTags(s.match(/<h2\b[^>]*>([\s\S]*?)<\/h2>/)?.[1] ?? "").replace(/\u200b|#$/g, "").trim();
    if (!/href="[^"]*\/learn\//.test(s)) unlinked.push(`${r}: section "${title}" has no link to Learn`);
  }
}
errors.push(...unlinked);

if (errors.length) {
  console.error(errors.join("\n"));
  console.error(`\ndocs:check failed: ${errors.length} problem(s)`);
  process.exit(1);
}
console.log(`docs:check ok: ${pages.size} pages, ${current.length} URLs, ${stubs.size} redirect(s)`);
