# Third-Party Notices

OpenPortfolio is licensed under the MIT License (see [`LICENSE`](LICENSE)). That license applies **only** to the
source code and documentation in this repository. The project uses, bundles and ships third-party components that
remain under their own licenses. This file summarizes those components and the notices they require.

The lists below reflect the versions pinned in `go.mod` / `go.sum` and `frontend/package-lock.json` at the time of
the v0.1.0 release preparation. Exact transitive versions are resolved by those lock files. Full license texts are
included in the respective dependency packages (Go module cache, `node_modules`) and at the upstream locations
linked below.

---

## 1. Runtime components bundled into the application

### 1.1 Frontend JavaScript/CSS (bundled into `web/dist`)

| Component | Version | License | Copyright / notice |
| --- | --- | --- | --- |
| React, React DOM | 19.x | MIT | Copyright (c) Meta Platforms, Inc. and affiliates |
| TanStack Query | 5.x | MIT | Copyright (c) 2021-present Tanner Linsley |
| TanStack Router | 1.x | MIT | Copyright (c) 2021-present Tanner Linsley |
| TanStack Table | 8.x | MIT | Copyright (c) 2016 Tanner Linsley |
| Radix UI primitives (`react-checkbox`, `react-dialog`, `react-dropdown-menu`, `react-tabs`, and their runtime dependencies) | 1.x / 2.x | MIT | Copyright (c) 2022 WorkOS |
| Apache ECharts | 5.6.0 | Apache-2.0 | Copyright 2017-2024 The Apache Software Foundation. Includes zrender (BSD-3-Clause, Copyright (c) 2017, Baidu Inc.). See `NOTICE` below. |
| Motion | 12.x | MIT | Copyright (c) 2024 Motion B.V. |
| Lucide React (icons) | 0.511.x | ISC | Portions held by Cole Bemis 2013-2022 as part of Feather (MIT); other portions by Lucide Contributors 2022 |
| class-variance-authority | 0.7.x | Apache-2.0 | — |
| clsx | 2.1.x | MIT | Copyright (c) Luke Edwards |
| tailwind-merge | 3.x | MIT | Copyright (c) 2021 Dany Castillo |
| Workbox (service worker runtime) | 7.4.x | MIT | Copyright 2018 Google LLC |
| Instrument Sans (self-hosted WOFF/WOFF2) | via `@fontsource/instrument-sans` 5.3.x | SIL Open Font License 1.1 | Copyright 2022 The Instrument Sans Project Authors |
| JetBrains Mono (self-hosted WOFF/WOFF2) | via `@fontsource/jetbrains-mono` 5.3.x | SIL Open Font License 1.1 | Copyright 2020 The JetBrains Mono Project Authors |

**Apache ECharts NOTICE**

```text
Apache ECharts
Copyright 2017-2024 The Apache Software Foundation

This product includes software developed at
The Apache Software Foundation (https://www.apache.org/).
```

The APACHE ECHARTS, React, TanStack, Radix, Motion, Lucide, Workbox, font and other packages are used under their
respective licenses. Copies of the MIT, ISC, BSD-3-Clause and Apache-2.0 license texts are available in the upstream
packages and at <https://opensource.org/licenses/>. The SIL Open Font License 1.1 is available at
<https://openfontlicense.org/open-font-license-official-text/>.

### 1.2 Go backend modules

| Module | Version | License | Copyright |
| --- | --- | --- | --- |
| `github.com/cockroachdb/apd/v3` | v3.2.1 | Apache-2.0 | CockroachDB authors (Apache License 2.0) |
| `github.com/google/uuid` | v1.6.0 | BSD-3-Clause | Copyright (c) 2009, 2014 Google Inc. |
| `golang.org/x/crypto` | v0.47.0 | BSD-3-Clause | Copyright 2009 The Go Authors |
| `golang.org/x/sys` | v0.47.0 | BSD-3-Clause | Copyright 2009 The Go Authors |
| `modernc.org/sqlite` | v1.58.0 | BSD-3-Clause | Copyright (c) 2017 The Sqlite Authors. Includes SQLite (public domain) and sqlite-vec (MIT, Copyright (c) 2024 Alex Garcia). |
| `modernc.org/libc` | v1.75.6 | BSD-3-Clause | Copyright (c) 2017 The Libc Authors. Includes third-party notices in `LICENSE-3RD-PARTY.md`. |
| `modernc.org/mathutil` | v1.7.1 | BSD-3-Clause | Copyright (c) 2014 The mathutil Authors |
| `modernc.org/memory` | v1.12.1 | BSD-3-Clause | Copyright (c) 2017 The Memory Authors. Includes components under BSD-3-Clause / MIT (see module `LICENSE-*` files). |
| `github.com/dustin/go-humanize` | v1.0.1 | MIT | Copyright (c) 2005-2008 Dustin Sallings |
| `github.com/mattn/go-isatty` | v0.0.24 | MIT | Copyright (c) Yasuhiro MATSUMOTO |
| `github.com/ncruces/go-strftime` | v1.0.0 | MIT | Copyright (c) 2022 Nuno Cruces |
| `github.com/remyoudompheng/bigfft` | v0.0.0-20230129092748-24d4a6f8daec | BSD-3-Clause | Copyright (c) 2012 The Go Authors |

### 1.3 Container runtime (Alpine Linux image)

The runtime stage is based on `alpine:3.21` and installs these Alpine packages:

| Package | License | Notes |
| --- | --- | --- |
| `poppler-utils` (provides `pdftotext`) | GPL-2.0-or-later (Poppler; individual source files may carry compatible licenses) | See section 2 below. |
| `tzdata` | Public domain / IANA | Time-zone data. |
| `ca-certificates` | MPL-2.0 (Mozilla CA certificate bundle) | CA trust store. |
| Alpine base packages (musl libc, BusyBox, apk-tools, etc.) | MIT, GPL-2.0, BSD and others | Per-package license metadata is recorded in the Alpine package database inside the image. |

The `node:22-alpine` and `golang:1.25-alpine` images are build stages only and are not part of the published runtime
image.

---

## 2. Poppler / `pdftotext` (GPL-2.0-or-later)

OpenPortfolio invokes **`pdftotext`** from `poppler-utils` as a separate executable (`CGO_ENABLED=0`, no linking) on
demand, with a timeout and size limit. Poppler is an independent program licensed under the **GNU General Public
License, version 2 or later** (GPL-2.0-or-later). It is **not** linked into the Go binary, and the OpenPortfolio source
code is not a derivative work of Poppler.

The runtime Docker image includes the unmodified `poppler-utils` binaries installed from the Alpine Linux package
repositories. If you distribute such an image (or a modified version of Poppler), the GPL obligations for Poppler
apply to that component: you must provide the corresponding source code (or a written offer valid for at least three
years) and preserve the GPL notices. Source is available from Alpine's package repositories and from
<https://poppler.freedesktop.org/>. The OpenPortfolio project does not publish container images; if images are
published later, this obligation must be handled by the publisher.

---

## 3. Build- and test-time components (not shipped in the runtime image)

| Component | Version (approx.) | License | Use |
| --- | --- | --- | --- |
| Vite, `@vitejs/plugin-react`, `vite-plugin-pwa` | 6.x / 4.x / 1.x | MIT | Frontend build |
| TypeScript | 5.9.x | Apache-2.0 | Type checking / build |
| Tailwind CSS, `@tailwindcss/vite` | 4.x | MIT | CSS build |
| Playwright (`@playwright/test`) | 1.66.x | Apache-2.0 | Browser tests |
| `@axe-core/playwright`, axe-core | 4.x | MPL-2.0 | Accessibility tests |
| Workbox build tooling (`workbox-build` and its transitive dependencies) | 7.4.x | MIT (and other permissive licenses) | Service-worker build |

These packages are used to build and test OpenPortfolio. Several are not included in the final image. Their
transitive dependencies are resolved by `frontend/package-lock.json`; license metadata for each package is present in
`frontend/node_modules/<package>/package.json` and its `LICENSE` file.

---

## 4. Development / quality tooling

- Go standard library and toolchain: BSD-3-Clause (Copyright The Go Authors).
- Node.js and npm: Node.js is MIT-style; npm is Artistic-2.0. These are build tools only.
- PowerShell scripts in `scripts/` use only built-in PowerShell/.NET and Docker CLI functionality.

---

## 5. Assets and reference material

- The **OpenPortfolio icon** (`frontend/public/icon.svg`) is an original work created for this project.
- The four SVGs under `docs/references/parqet/` are **original abstract wireframes** created for this repository.
  They contain synthetic curves and generic labels only. They do not embed Parqet screenshots, logos, trademarks or
  other proprietary assets. See [`docs/references/parqet/README.md`](docs/references/parqet/README.md).
- The design analysis in `docs/analysis/` and `docs/design/` records observations of a publicly accessible user
  interface. No third-party source code, screenshots, logos or brand assets are copied into this repository.
- "Parqet" is a trademark of its respective owner. OpenPortfolio is an independent project and is not affiliated with,
  endorsed by or sponsored by Parqet or any broker named in the documentation.

---

## 6. License texts

| License | Where to find the full text |
| --- | --- |
| MIT | <https://opensource.org/license/mit> (also in each MIT dependency package) |
| ISC | <https://opensource.org/license/isc-license-txt> (Lucide) |
| BSD-3-Clause | <https://opensource.org/license/bsd-3-clause> (Go modules, zrender) |
| Apache-2.0 | <https://www.apache.org/licenses/LICENSE-2.0> (apd, ECharts, class-variance-authority, TypeScript, Playwright) |
| SIL OFL 1.1 | <https://openfontlicense.org/open-font-license-official-text/> (Instrument Sans, JetBrains Mono) |
| MPL-2.0 | <https://www.mozilla.org/MPL/2.0/> (axe-core, ca-certificates) |
| GPL-2.0-or-later | <https://www.gnu.org/licenses/old-licenses/gpl-2.0.html> (Poppler) |

If you redistribute OpenPortfolio or a container image built from it, keep this file, the `LICENSE` file and the
third-party license files that apply to the components you distribute. If you modify any third-party component or
bundle additional assets, review the corresponding license obligations before publishing.
