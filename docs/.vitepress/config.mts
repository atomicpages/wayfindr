import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { defineConfig } from "vitepress";
import llmstxt, {
  copyOrDownloadAsMarkdownButtons,
} from "vitepress-plugin-llms";

// Kept out of the site and out of llms.txt: engineering docs and this
// folder's own notes for contributors.
const excluded = ["internal/**", "CONTEXT.md"];

const origin = "https://atomicpages.github.io";

export default defineConfig({
  lang: "en-US",
  title: "Wayfindr",
  description:
    "An MCP gateway: every MCP server behind one daemon and two tools.",
  base: "/wayfindr/",
  head: [
    [
      "link",
      { rel: "icon", type: "image/svg+xml", href: "/wayfindr/favicon.svg" },
    ],
  ],
  srcExclude: excluded,
  cleanUrls: true,
  lastUpdated: true,
  // Moved pages: docs/redirects.json maps old path -> new path. GitHub Pages
  // has no server redirects, so each entry becomes a stub page.
  buildEnd(siteConfig) {
    const redirects: Record<string, string> = JSON.parse(
      readFileSync(join(siteConfig.srcDir, "redirects.json"), "utf8"),
    );
    for (const [from, to] of Object.entries(redirects)) {
      if (!from.startsWith("/") || !to.startsWith("/")) {
        throw new Error(
          `redirects.json: "${from}" -> "${to}" must be absolute paths`,
        );
      }
      const out = join(
        siteConfig.outDir,
        from.endsWith("/") ? `${from}index.html` : `${from}.html`,
      );
      mkdirSync(dirname(out), { recursive: true });
      writeFileSync(
        out,
        redirectStub(siteConfig.site.base + to.slice(1), to.includes("#")),
      );
    }
  },
  vite: {
    plugins: [
      llmstxt({
        domain: "https://atomicpages.github.io",
        ignoreFiles: excluded,
      }),
    ],
  },
  markdown: {
    config(md) {
      md.use(copyOrDownloadAsMarkdownButtons);
    },
  },

  themeConfig: {
    logo: {
      light: "/logo.svg",
      dark: "/logo-dark.svg",
      alt: "Wayfindr",
    },
    siteTitle: false,
    nav: [
      { text: "Quick Start", link: "/quick-start/local-agent" },
      { text: "Learn", link: "/learn/" },
      { text: "Guides", link: "/guide/clients" },
      { text: "Reference", link: "/reference/cli" },
      { text: "Architecture", link: "/architecture/how-it-works" },
    ],

    sidebar: {
      "/quick-start/": docsSidebar(),
      "/learn/": docsSidebar(),
      "/guide/": docsSidebar(),
      "/reference/": [
        {
          text: "Reference",
          items: [
            { text: "CLI", link: "/reference/cli" },
            { text: "Configuration", link: "/reference/configuration" },
            { text: "Meta-Tools", link: "/reference/meta-tools" },
            {
              text: "Paths and Environment",
              link: "/reference/paths-and-environment",
            },
            { text: "HTTP Endpoints", link: "/reference/http" },
            { text: "Compatibility", link: "/reference/compatibility" },
            { text: "Metrics", link: "/reference/metrics" },
            { text: "Telemetry", link: "/reference/telemetry" },
          ],
        },
      ],
      "/architecture/": architectureSidebar(),
      "/adr/": architectureSidebar(),
    },

    socialLinks: [
      { icon: "github", link: "https://github.com/atomicpages/wayfindr" },
    ],

    editLink: {
      pattern: "https://github.com/atomicpages/wayfindr/edit/main/docs/:path",
      text: "Edit this page on GitHub",
    },

    search: {
      provider: "local",
    },

    footer: {
      message: "Released under the Apache 2.0 License.",
      copyright: "Copyright © 2026 Dennis Thompson",
    },
  },
});

// One sidebar for the reading path: quick starts first, then Learn in
// learning-graph order, then the task guides.
function docsSidebar() {
  return [
    {
      text: "Quick Start",
      items: [
        { text: "A local agent", link: "/quick-start/local-agent" },
        { text: "A cloud agent", link: "/quick-start/cloud-agent" },
      ],
    },
    {
      text: "Learn",
      items: [
        { text: "Why Wayfindr", link: "/learn/" },
        { text: "The daemon and its clients", link: "/learn/daemon" },
        { text: "Connectors", link: "/learn/connectors" },
        { text: "Search and the two tools", link: "/learn/search" },
        { text: "Credentials", link: "/learn/credentials" },
        { text: "Limiting what agents reach", link: "/learn/narrowing" },
        { text: "Cloud agents", link: "/learn/cloud-agents" },
        { text: "Seeing what happens", link: "/learn/observing" },
      ],
    },
    {
      text: "Set up",
      collapsed: false,
      items: [
        { text: "Install Wayfindr", link: "/guide/installation" },
        { text: "Connect your agent", link: "/guide/clients" },
        { text: "Run the daemon", link: "/guide/running" },
        {
          text: "Give a cloud agent your connectors",
          link: "/guide/cloud-agents",
        },
      ],
    },
    {
      text: "Connectors",
      collapsed: false,
      items: [
        { text: "Add, fix, and remove a connector", link: "/guide/connectors" },
        { text: "Sign in to a connector", link: "/guide/authentication" },
        {
          text: "Connect a server behind Okta or Entra ID",
          link: "/guide/authentication-enterprise",
        },
        {
          text: "Let a service connector get its own tokens",
          link: "/guide/authentication-unattended",
        },
        { text: "Store an API key as a secret", link: "/guide/secrets" },
        {
          text: "Test a tool before your agent uses it",
          link: "/guide/testing-tools",
        },
      ],
    },
    {
      text: "Limit what agents use",
      collapsed: false,
      items: [
        { text: "Choose how to limit agents", link: "/guide/access/" },
        {
          text: "Limit which tools agents can call",
          link: "/guide/access/tools-lists",
        },
        {
          text: "Limit tools for one project",
          link: "/guide/access/project-scopes",
        },
        {
          text: "Give each project its own tools",
          link: "/guide/access/profiles",
        },
        {
          text: "Limit what an unattended agent can reach",
          link: "/guide/access/scoped-tokens",
        },
      ],
    },
    {
      text: "Search",
      collapsed: false,
      items: [
        { text: "Check what an agent's search returns", link: "/guide/search" },
        { text: "Turn on semantic search", link: "/guide/embeddings" },
      ],
    },
    {
      text: "Operate",
      collapsed: false,
      items: [
        {
          text: "See what agents called and what's broken",
          link: "/guide/monitoring",
        },
        { text: "Use the web console", link: "/guide/console" },
        { text: "Choose SQLite or Postgres", link: "/guide/storage" },
        { text: "Review what Wayfindr protects", link: "/guide/security" },
        { text: "Troubleshooting", link: "/guide/troubleshooting" },
        {
          text: "Troubleshooting OAuth and TLS",
          link: "/guide/troubleshooting-oauth",
        },
      ],
    },
  ];
}

function architectureSidebar() {
  return [
    {
      text: "Architecture",
      items: [{ text: "How It Works", link: "/architecture/how-it-works" }],
    },
    {
      text: "Decisions",
      items: [
        { text: "Overview", link: "/adr/" },
        { text: "0001 Two meta-tools", link: "/adr/0001-two-meta-tools" },
        { text: "0002 Go single binary", link: "/adr/0002-go-single-binary" },
        { text: "0003 Single daemon", link: "/adr/0003-single-daemon" },
        {
          text: "0004 Lazy single-flight refresh",
          link: "/adr/0004-lazy-single-flight-refresh",
        },
        {
          text: "0005 Store owns hybrid search",
          link: "/adr/0005-store-owns-hybrid-search",
        },
        { text: "0006 TOML config and secrets", link: "/adr/0006-toml-config" },
        {
          text: "0007 OAuth discovery and registration",
          link: "/adr/0007-oauth-discovery-and-registration",
        },
        { text: "0008 Relay elicitation", link: "/adr/0008-relay-elicitation" },
        {
          text: "0009 Tool policy in the gateway",
          link: "/adr/0009-tool-policy-in-the-gateway",
        },
        { text: "0010 Project scopes", link: "/adr/0010-project-scopes" },
        { text: "0011 Named profiles", link: "/adr/0011-named-profiles" },
        {
          text: "0012 Scoped client tokens",
          link: "/adr/0012-scoped-client-tokens",
        },
        {
          text: "0013 Stateless MCP server",
          link: "/adr/0013-stateless-mcp-server",
        },
        { text: "0014 Call log", link: "/adr/0014-call-log" },
        {
          text: "0015 Credential health warnings",
          link: "/adr/0015-credential-health-warnings",
        },
        { text: "0016 Local web console", link: "/adr/0016-local-web-console" },
        {
          text: "0017 Console adds connectors",
          link: "/adr/0017-console-adds-connectors",
        },
        {
          text: "0018 Grants, client auth, sender constraints",
          link: "/adr/0018-grants-client-authentication-sender-constraints",
        },
        {
          text: "0019 Connector logos from theSVG",
          link: "/adr/0019-connector-logos-from-thesvg",
        },
        {
          text: "0020 Opt-in usage telemetry",
          link: "/adr/0020-opt-in-usage-telemetry",
        },
        {
          text: "0021 Remote client tokens",
          link: "/adr/0021-remote-client-tokens",
        },
        {
          text: "0022 Authorization server",
          link: "/adr/0022-authorization-server-for-remote-clients",
        },
        {
          text: "0023 Self-update",
          link: "/adr/0023-self-update",
        },
        {
          text: "0024 Approval gates",
          link: "/adr/0024-approval-gates-on-remote-clients",
        },
        {
          text: "0025 Operator metrics",
          link: "/adr/0025-operator-metrics-otel",
        },
        {
          text: "0026 Sealed capture",
          link: "/adr/0026-sealed-capture",
        },
        {
          text: "0027 Event log and definition history",
          link: "/adr/0027-event-log-and-definition-history",
        },
      ],
    },
  ];
}

// A minimal page that sends visitors (and the old URL's #fragment, when the
// mapping names none) to the new location. The marker meta tag is how
// scripts/docs-check.ts tells stubs from real pages.
function redirectStub(href: string, hasFragment: boolean) {
  const url = JSON.stringify(href);
  const keepHash = hasFragment ? "" : " + location.hash";
  return `<!DOCTYPE html>
<html lang="en-US">
  <head>
    <meta charset="utf-8">
    <title>Redirecting…</title>
    <meta name="robots" content="noindex">
    <meta name="wayfindr-redirect" content="${href}">
    <link rel="canonical" href="${origin}${href}">
    <script>location.replace(${url}${keepHash})</script>
    <meta http-equiv="refresh" content="0; url=${href}">
  </head>
  <body>
    <p>This page moved to <a href="${href}">${href}</a>.</p>
  </body>
</html>
`;
}
