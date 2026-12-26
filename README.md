# PIG - Postgres Install Genius

[![Website: pig.pgsty.com](https://img.shields.io/badge/Website-pig.pgsty.com-slategray?style=flat&logo=cilium&logoColor=white)](https://pig.pgsty.com/)
[![Doc: pig](https://img.shields.io/badge/Docs-pig-slategray?style=flat)](https://pig.pgsty.com/docs/)
[![Version: v1.15.0](https://img.shields.io/badge/version-v1.15.0-slategray?style=flat)](#pig-1150)
[![Pigsty: v4.7.1](https://img.shields.io/badge/Pigsty-v4.7.1-slategray?style=flat)](https://pigsty.io/docs/about/release)
[![License: Apache-2.0](https://img.shields.io/github/license/pgsty/pig?logo=opensourceinitiative&logoColor=green&color=slategray)](https://github.com/pgsty/pig/blob/main/LICENSE)
[![Extensions: 638](https://img.shields.io/badge/extensions-638-%233E668F?style=flat&logo=postgresql&logoColor=white&labelColor=3E668F)](https://pig.pgsty.com/ext/#catalog-count)

[**pig**](https://pig.pgsty.com/intro/) is an open-source PostgreSQL and extension package manager for [mainstream](https://pigsty.io/ext/os/) (EL/Debian/Ubuntu) Linux.

Install PostgreSQL 15–19 through the native package manager on `amd64` or `arm64` Linux. PIG's [bundled catalog](cli/ext/assets/extension.csv) contains 638 entries.

PIG-owned commands can emit self-describing structured results with `-o json` or `-o yaml`, making it an **Agent-Friendly** PostgreSQL CLI tool. Native passthrough commands retain their own interaction and output contract.
Also explore the full [**PGEXT.CLOUD directory**](https://pgext.cloud/) of PostgreSQL extensions.

## PIG 1.15.0

The 1.15.0 source targets Pigsty 4.7.1. Fresh installs default to PG 19, with an upper limit of 18 on EL 8 and for Babelfish. Specify `-v 18` to keep installing PG 18. [`pig pg tune`](https://pig.pgsty.com/pg/#pg-tune) detects memory and disk capacity on Linux and macOS.

For the stable release, see the [1.14.1 manual](https://pig.pgsty.com/v1.14/docs/), [release notes](https://pig.pgsty.com/release/pig-1.14.1/), [downloads](https://pig.pgsty.com/download/) and [SHA-256 checksums](https://github.com/pgsty/pig/releases/download/v1.14.1/checksums.txt).

Use [Pigsty module commands](https://pig.pgsty.com/ops/) to inspect and change PostgreSQL clusters, nodes, infrastructure, etcd and Redis from one inventory. Each of the 49 changes supports a static `--plan`. During execution, the task board shows progress and PIG checks the result on the affected hosts. Start a new [Pigsty project](https://pig.pgsty.com/sty/) with `pig sty setup` and check its readiness with `pig sty check`.

If you use a cached extension catalog, back up any local edits before running `pig ext reload` under the account that uses it. Hosts upgrading from v1.11.0 should follow the [repository and catalog migration instructions](https://pig.pgsty.com/release/pig-1.12.0/#upgrade).

## Current catalog snapshot

PIG 1.15.0 bundles **638 entries**, including packaged SQL utilities. Of these, **565** list PostgreSQL 19 support. The entries map to **530** distinct package names including PostgreSQL contrib modules. `pig ext avail` covers **467** non-contrib package families.

Use `pig ext avail` to check package availability for your platform and PostgreSQL major. Run `pig ext reload` to use a newer catalog in place of the bundled snapshot.

[![PostgreSQL Extension Ecosystem](https://pigsty.io/img/pigsty/ecosystem.jpg)](https://medium.com/@fengruohang/postgres-is-eating-the-database-world-157c204dcfc4)


--------

## Get Started

[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-19,18,17,16,15-%233E668F?style=flat&logo=postgresql&labelColor=3E668F&logoColor=white)](https://pig.pgsty.com/pg/)
[![Linux](https://img.shields.io/badge/Linux-amd64/arm64-%23FCC624?style=flat&logo=linux&labelColor=FCC624&logoColor=black)](https://pig.pgsty.com/intro/#linux-compatibility)
[![EL Support: 8/9/10](https://img.shields.io/badge/EL-8/9/10-red?style=flat&logo=redhat&logoColor=red)](https://pig.pgsty.com/intro/#linux-compatibility)
[![Debian Support: 12/13](https://img.shields.io/badge/Debian-12/13-%23A81D33?style=flat&logo=debian&logoColor=%23A81D33)](https://pig.pgsty.com/intro/#linux-compatibility)
[![Ubuntu Support: 22/24/26](https://img.shields.io/badge/Ubuntu-22/24/26-%23E95420?style=flat&logo=ubuntu&logoColor=%23E95420)](https://pig.pgsty.com/intro/#linux-compatibility)

[**Install**](https://pig.pgsty.com/install/) the `pig` package first, (you can also use `apt` / `dnf` or just copy the binary)

```bash
curl -fsSL https://repo.pigsty.io/pig | bash
```

Then add the PostgreSQL repositories and install PostgreSQL with TimescaleDB.

```bash
$ pig repo add pgsql -u             # enable the regular PGDG and Pigsty repositories
$ pig install pgsql-main timescaledb
```

These commands install host packages. Creating or configuring an extension inside a database is a separate PostgreSQL operation. Check the [advanced usage](#advanced-usage) for details and the [full extension catalog](https://pigsty.io/ext/list/).

[![asciicast](https://asciinema.org/a/695902.svg)](https://asciinema.org/a/695902)



--------

## Installation

The `pig` util is a standalone Go binary with no dependencies. You can install it with:

```bash
curl -fsSL https://repo.pigsty.io/pig | bash   # cloudflare default
curl -fsSL https://repo.pigsty.cc/pig | bash   # mainland china mirror
```

You can also download the release binary or install PIG with its signing key on Debian 12/13,
Ubuntu 22.04/24.04/26.04, and Enterprise Linux 8/9/10. Follow the
[APT and DNF installation instructions](https://pig.pgsty.com/install/#repository-installation).

On Linux, `pig update` installs a release package from the mirror. The version available through APT or YUM may differ.

```bash
sudo pig update             # latest release
sudo pig update -v 1.14.1   # pin the stable release
pig version                 # verify the installed version
pig ext reload              # update extension catalog metadata only
```




--------

## Advanced Usage

> [!NOTE]
> command outputs below are illustrative snapshots; exact package/version lists vary by OS, architecture, PostgreSQL major, and repository snapshot.

**Environment Status**

```bash
pig status                    # show os & pg & pig status
pig repo status               # show upstream repo status
pig ext  status               # show pg extensions status
```

**Extension Management**

```bash
pig ext list    [query]       # list & search extensions
pig ext info    <ext...>      # get information for specific extensions
pig ext avail   [ext...]      # show extension availability matrix
pig ext status  [-c] [-v VERSION] # show host-visible files for a PostgreSQL installation
pig ext scan                  # scan installed extensions for active pg
pig ext add     <ext...>      # install extension packages for a PostgreSQL version
pig ext rm      <ext...>      # remove extension packages for a PostgreSQL version
pig ext update  [ext...]      # update extension to the latest version
pig ext import  <ext...>      # download extension packages to a local repo
pig ext link    <version|path|none> # link a PostgreSQL installation into PATH
pig ext reload                # reload the latest extension catalog
```

**Repo Management**

```bash
pig repo list                    # available repo list
pig repo info   [repo|module...] # show repo info
pig repo status                  # show current repo status
pig repo add    [repo|module...] # add repo and modules
pig repo set    [repo|module...] # overwrite & update after add
pig repo rm     [module...]      # back up all, or confirm deletion of named modules
pig repo update                  # update repo pkg cache
pig repo create                  # create repo on current system
pig repo boot                    # boot repo from offline package
pig repo cache                   # cache repo as offline package
pig repo reload                  # reload repo catalog to latest version
```

**Build Management**

```bash
pig build repo [module...]       # initialize required build repositories
pig build tool  [mini|full|...]  # init build toolset
pig build proxy [id@host:port]   # install/verify Xray; also has client/server modes
pig build rust  [-m] [-y]        # install Rust and Cargo, optionally use mirrors
pig build pgrx  [-v 0.20.1]      # install and initialize cargo-pgrx
pig build spec                   # init build spec repo
pig build get   <pkg...>         # download named source tarballs
pig build dep   <pkg...>         # install extension build dependencies
pig build ext   <pkg...>         # build named extension packages
pig build pkg   <pkg...>         # get+dep+ext in one pass; debug packages by default
```

**PostgreSQL and Operations**

PIG also includes local PostgreSQL, Patroni, pgBackRest, PITR, inventory, and Pigsty administration commands. These workflows have their own safety and output contracts; use `--plan` where supported and pass `--yes` explicitly for destructive automation.

```bash
pig context -o json                         # host, PostgreSQL, Patroni, backup, and extension context
pig pg status                                # inspect the local PostgreSQL instance
pig pg start                                 # start the local instance
pig pt list pg-meta                          # native Patroni cluster command
pig pb backup full                           # create a full pgBackRest backup
pig pitr -d --plan                           # preview an orchestrated PITR workflow
pig inventory info                           # identify the active Inventory source
pig inv d PGSQL                              # describe the declared PostgreSQL clusters
pig inv de pg-meta                           # inspect one named cluster
pig inventory validate                       # validate a static Inventory file
pig inv df candidate.yml                     # compare with a candidate file
pig do pgsql-ext <cls> [ext...]              # run a bounded Pigsty extension task
pig pe get                                    # query pg_exporter metrics
pig sty template --pg 18                     # find templates for PostgreSQL 18
pig sty check -H . -i lab.yml                # check the selected project
pig pgsql list pg-test -H . -i lab.yml       # resolve the declared cluster
pig redis del-ins redis-ms-1-6380 -H . -i lab.yml --plan
```

See the [command reference](https://pig.pgsty.com/cmd/) for the complete command surface and the individual guides for [PostgreSQL](https://pig.pgsty.com/pg/), [Patroni](https://pig.pgsty.com/pt/), [pgBackRest](https://pig.pgsty.com/pb/), [PITR](https://pig.pgsty.com/pitr/), and [Inventory](https://pig.pgsty.com/inventory/).

`pig install` and repository commands manage host packages. `pig pg` manages a local PostgreSQL instance, `pig pt` forwards native Patroni commands, `pig pb restore` is a low-level pgBackRest primitive, and `pig pitr` orchestrates a recovery workflow with its own stop/start and confirmation rules. Commands such as `inventory show` and native passthrough commands keep their native text output.

**Radical Repo Admin**

The default `pig repo add pgsql` adds the [`PGDG`](https://pig.pgsty.com/repo/) and [`PIGSTY`](https://pig.pgsty.com/repo/) PostgreSQL repositories to your system. The following command backs up and overwrites the existing repository configuration, then adds the required node, PostgreSQL, and infrastructure repositories.

```bash
pig repo add all -ru         # add all repos, remove old entries, and update the cache
pig repo set                 # set the node, pgsql, and infra repository set
```

`repo set` is the stronger form of `repo add`: it replaces the selected repository set and refreshes the cache. Use `pig repo add all -r -u` when you want the equivalent explicit flags.

With no module names, `pig repo rm` moves current repository files into the backup directory. Named removal deletes the selected files without a backup. Preview with `pig repo rm pgdg --plan` and pass `-y` in scripts.

You can recover backed-up repos from `/etc/apt/sources.list.d/backup` or `/etc/yum.repos.d/backup`.


**Install PostgreSQL**

For `pig install` and `pig ext add`, use `-v 18` or `-p /path/to/pg_config` to choose the target.
Otherwise PIG checks `pg_config` on PATH, the `/usr/pgsql` link and installed versions, preferring the latest stable installation.
On a fresh host, generic PostgreSQL packages default to PG 19. EL 8 and Babelfish cap implicit targets at PG 18, even if PIG detects PG 19. Use `-v 19` to select the Babelfish alpha on a supported platform.
Numbered aliases select their own major. Use `-v` to target other extensions in the same command.

```bash
pig install pg19-main        # install PostgreSQL 19 with pg_repack and other essentials
pig install pgsql-main age -v 18  # Apache AGE requires an older major
pig install pg18             # install PostgreSQL 18 kernel packages
pig install pg17             # install PostgreSQL 17 kernel packages
pig install pg16-mini        # install PostgreSQL 16 minimal packages
pig install pg15 -y          # install PostgreSQL 15 packages with auto-confirm

pig install pg17 --plan          # preview translated native install command
pig install postgis -v 17 -o json --plan   # preview in structured JSON output
```

The `pg<major>-<profile>` aliases include `mini`, `core`, `main`, `client`, and `devel` variants. To request an exact package version, append `=VERSION` when that version is present in the configured native repository. The compatibility alias `pig ext install` is still accepted; `pig ext add` is the current spelling.

You can link the installed PostgreSQL to the system path with:

```bash
pig ext link 17               # create /usr/pgsql -> /usr/pgsql-17 or /usr/lib/postgresql/17 and put its bin dir in your PATH
. /etc/profile.d/pgsql.sh     # reload the path and take effect immediately
```

**Using Alias**

`pig install` and `pig ext add` translate aliases. Static package groups follow the host OS and architecture.
Category groups select packages from the current catalog for the requested PostgreSQL major. [Package aliases](https://pig.pgsty.com/ext/#package-aliases)

Common PostgreSQL kernel aliases:

```text
pg<ver>                  pgsql
pg<ver>-mini             pg<ver>-core
pg<ver>-full             pg<ver>-main
pg<ver>-client           pg<ver>-server
pg<ver>-devel            pg<ver>-basic
pg<ver>-contrib
```

Dynamic category aliases (`pg19-gis`, `pg18-rag`, `pgsql-olap`, ...):

```text
time, gis, rag, fts, olap, feat, lang, type,
util, func, admin, stat, sec, fdw, sim, etl
```

Common static alias keys (some utility aliases are OS-specific):

```text
agensgraph, ansible, babelfish, cloudberry, docker, ferretdb,
hunspell, infra, infra-extra, ivorysql, java-runtime, kafka-stack,
kube-runtime, kubernetes, node, node-bootstrap, openhalodb, orioledb,
patroni, percona-core, percona-main, pgedge, pgsql-common, polardb,
postgresql, supabase, timescaledb-utils, victoria, vlogs, vmetrics, vtraces
```

Preview the GIS group and the optional pgRouting package separately with `--plan`.

```bash
pig install pg18-gis --plan
pig install pgrouting -v 18 --plan    # resolves to postgresql-18-pgrouting on Debian
```


<details><summary>More Alias</summary>

These examples use EL package names. OpenHalo and Mimus expand `$v` to `19` even when another PostgreSQL major is active. Both require `19` if you specify `-v`.

```yaml
"postgresql":          "postgresql$v postgresql$v-server postgresql$v-libs postgresql$v-contrib postgresql$v-plperl postgresql$v-plpython3 postgresql$v-pltcl"
"pgsql-common":        "patroni patroni-etcd pgbouncer pgbackrest pg-exporter pgbackrest-exporter vip-manager"
"patroni":             "patroni patroni-etcd"
"pg-activity":         "pg_activity"
"pg-filedump":         "pg_filedump"
"timescaledb-utils":   "timescaledb-tools timescaledb-event-streamer"
"ivorysql":            "ivorysql-$v ivorysql-$v-contrib"
"agensgraph":          "agensgraph-$v"
"pgedge":              "pgedge-$v"
"polardb":             "polardb-$v"
"orioledb":            "orioledb-$v"
"orioledb-server":     "orioledb-$v"
"openhalo":            "openhalodb-$v"
"openhalodb":          "openhalodb-$v"
"mimus":               "mimus-$v mimus-$v-contrib"
"percona-core":        "percona-postgresql18,percona-postgresql18-server,percona-postgresql18-contrib,percona-postgresql18-plperl,percona-postgresql18-plpython3,percona-postgresql18-pltcl,percona-pg_tde18"
"percona-main":        "percona-postgresql18,percona-postgresql18-server,percona-postgresql18-contrib,percona-postgresql18-plperl,percona-postgresql18-plpython3,percona-postgresql18-pltcl,percona-pg_tde18,percona-postgis35_18,percona-postgis35_18-client,percona-postgis35_18-utils,percona-pgvector_18,percona-wal2json18,percona-pg_repack18,percona-pgaudit18,percona-pgaudit18_set_user,percona-pg_stat_monitor18,percona-pg_gather"
"ferretdb":            "ferretdb2"
"victoria":            "victoria-metrics victoria-metrics-cluster vmutils grafana-victoriametrics-ds victoria-logs vlogscli vlagent victoria-traces grafana-victorialogs-ds"
"vmetrics":            "victoria-metrics victoria-metrics-cluster vmutils"
"vlogs":               "victoria-logs vlogscli vlagent"
"vtraces":             "victoria-traces"
```

</details>



**Install for another PG**

`pig` will use the default postgres installation in your active `PATH`,
but you can install extensions for a specific installation with `-v` (when using the PGDG convention),
or passing any `pg_config` path for custom installation.

```bash
pig ext add pg_duckdb -v 17     # install the extension for pg17
pig ext add pg_duckdb -p /usr/lib/postgresql/16/bin/pg_config    # specify a pg16 pg_config
```

**Install a Specific Version**

You can also install PostgreSQL kernel packages with:

```bash
pig install pgvector -v 18       # install pgvector for PostgreSQL 18
pig install pgvector=VERSION     # request an exact repository package version
```

> The **APT** repository may only retain the latest minor version for a package; exact-version requests must match the version string published by the configured repository.


**Search extensions and check package availability**

```bash
pig ext list olap -v 18         # search the catalog for PostgreSQL 18
pig ext info pg_duckdb          # show metadata and installation requirements
pig ext info pg_duckdb -o json  # get the same metadata as JSON
pig ext avail postgis pgvector  # compare packages across platforms and PostgreSQL majors
pig ext avail                   # show the package matrix for the current host
```

For example, on Debian 13 arm64 the current catalog lists packages for 460 of the 467 non-contrib package families. Use the named form, such as `pig ext avail pgvector`, to see which version each platform provides.

**List repositories**

```bash
pig repo list                 # repositories and modules for this host
pig repo list all -o json     # complete catalog, with availability for this host
pig repo info pgsql           # regional URLs and signing policy for PostgreSQL sources
pig repo status               # source files on this host
```

On macOS, use `pig repo list all` to browse the Linux repository catalog. See the [repository reference](https://pig.pgsty.com/repo/#inspect-repositories).

**Pigsty Management**

Use [pig sty](https://pig.pgsty.com/sty/) on the controller to prepare and deploy [Pigsty](https://pigsty.io/).
Check `pig sty --help` for commands available in your build.

```bash
pig sty template       # compare templates and address slots
pig sty setup          # prepare a standard project and the controller
pig inv desc           # review hosts and roles, edit drafts with pig inv edit
pig sty check          # check deployment readiness on the controller
pig sty deploy --plan  # preview the selected installation playbook
pig sty deploy         # start deployment immediately
pig sty status         # check declared service endpoints
```

When generating a new inventory, `sty setup` and `sty conf` follow the installed template's default (PG 19 for general Pigsty 4.7.1 templates). Select `--pg 18` for EL 8 targets.
Use `--pg 18` to select another supported major. In `sty setup`, `-v` selects the Pigsty release.
Setup preserves an existing `pigsty.yml`. To compare a new candidate, use `pig sty conf meta --pg 19 -O candidate.yml`.

For custom projects, use `pig sty init`, `pig sty boot`, and `pig sty conf -g` in place of setup.
For the slim and infra templates, use the `--playbook` suggested by setup for both preview and deployment.


**Usage in Docker**

The Debian 13 Dockerfile requests PIG 1.15.0 from the mirror by default. Until that package is published, build with the stable release from the repository root.

```bash
docker build --build-arg PIG_VERSION=1.14.1 -t pig-debian:13 - < Dockerfile
docker run --rm pig-debian:13 pig version
docker run --rm -it pig-debian:13
```

Inside the container, install PostgreSQL 18 and its extensions with:

```bash
pig repo set
pig install -y -v 18 pgsql pg_duckdb timescaledb postgis pgvector
```

**Build Extension**

You can even build RPM / DEB packages directly with the `pig build` subcommand. Source builds use Go 1.27.5 or later for the PIG CLI, and the default cargo-pgrx version is 0.20.1.

Build targets are explicit extension or package names. Debug packages are produced by default; pass `--nodbg` when they are not wanted. `pig build proxy` installs or verifies Xray, while `pig build proxy client --from ./client.uri` configures an HTTP/SOCKS client and `pig build proxy server --host ... --target ... --export ./client.uri` configures a VLESS/REALITY server. The legacy `id@host:port` client form remains available.

<details><summary>Prepare a Debian extension build environment</summary>

For a Debian build environment, start the `pig-debian:13` container above and run:

```bash
pig build repo
pig build tool
pig build spec
pig build rust
pig build pgrx
```

</details>

Then building an extension such as timescaledb is as simple as:

```bash
$ pig build pkg timescaledb  # now you can build extension with pig!
```



--------

## Compatibility

`pig` runs on: RHEL 8/9/10, Ubuntu 22.04/24.04/26.04, and Debian 12/13 and [compatible OS](https://pig.pgsty.com/intro/#linux-compatibility)

The macOS binary can query the catalog and operate on supported local files such as Pigsty inventories. PostgreSQL and extension package installation uses Linux APT/DNF repositories; use a supported Linux host for those operations.

|   Code   | Distribution                      |  `x86_64`  | `aarch64`  |
| :------: | --------------------------------- | :--------: | :--------: |
| **el10** | RHEL 10 / Rocky10 / Alma10  / ... | PG 19 - 15 | PG 19 - 15 |
| **el9**  | RHEL 9 / Rocky9 / Alma9  / ...    | PG 19 - 15 | PG 19 - 15 |
| **u26**  | Ubuntu 26.04 (`resolute`)         | PG 19 - 15 | PG 19 - 15 |
| **u24**  | Ubuntu 24.04 (`noble`)            | PG 19 - 15 | PG 19 - 15 |
| **u22**  | Ubuntu 22.04 (`jammy`)            | PG 19 - 15 | PG 19 - 15 |
| **d13**  | Debian 13 (`trixie`)              | PG 19 - 15 | PG 19 - 15 |
| **d12**  | Debian 12 (`bookworm`)            | PG 19 - 15 | PG 19 - 15 |
| **el8**  | RHEL 8 / Rocky8 / Alma8 / ...     | PG 18 - 15 | PG 18 - 15 |

--------

## About

[![Author: RuohangFeng](https://img.shields.io/badge/Author-Ruohang_Feng-steelblue?style=flat)](https://blog.vonng.com/en/about)
[![About: @Vonng](https://img.shields.io/badge/%40Vonng-steelblue?style=flat)](https://vonng.com/en/)
[![Mail: rh@vonng.com](https://img.shields.io/badge/rh%40vonng.com-steelblue?style=flat)](mailto:rh@vonng.com)
[![Copyright: 2018-2026 rh@vonng.com](https://img.shields.io/badge/Copyright-2026_(rh%40vonng.com)-red?logo=c&color=steelblue)](https://github.com/Vonng)
[![License: Apache](https://img.shields.io/badge/License-Apache--2.0-steelblue?style=flat&logo=opensourceinitiative&logoColor=green)](https://github.com/pgsty/pig/blob/main/LICENSE)

[![pig-meme](https://github.com/user-attachments/assets/4c2310a0-7551-4233-875f-18d0bd87a03e)](https://medium.com/@fengruohang/the-idea-way-to-deliver-postgresql-extensions-35646464bb71)
