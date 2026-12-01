# Dovecot source foundation (#156)

`mail-dovecot` is the sixth checked own image. It is an isolated build and
provenance foundation. Production Compose, its edge-address helper, password
interoperability and CLI continue to use the existing pinned vendor image until
#158. The release bundle's `images.txt` lists all six index digests; only the five
current production own-image references are substituted in Compose. Nothing in
this change activates a role or publishes an additional listener.

The approved recipe, JSON correction and ownership clarification (#137,
comments 7016644294, 7017120646 and 7017289569) bind the source choices.
The limited #156 readiness grant (comment 7018570697)
does not grant #157–159 readiness or native acceptance.

## Inputs and reconstruction

| Component | Exact input | Archive SHA256 |
| --- | --- | --- |
| Dovecot core 2.4.5 | `dovecot/core` commit `0cbb641e3e88d1616c2e8c1ff109c67c0985ddc6`, GitHub API commit tarball | `86b505af09f05134213165016e11fabb169da8ab290460a90bc475dcfc19b3d6` |
| Released auxiliary data | `https://dovecot.org/releases/2.4/dovecot-2.4.5.tar.gz` | `868c2686a61b5f8e00a3e4721789b1ab46e6528fd773a5fbed07a6ecba7731e6` |
| rxi/json.lua 0.1.2 | `rxi/json.lua` commit `d1e3b0f5d0f3d3493c7dadd0bb54135507fcebd7`, GitHub API commit tarball | `6c8d8163d0410fe1ad4a167730cacb5b8f02766543dbfd5ce9316dccf220247d` |

The literal URLs and checksums are in `images/dovecot/Dockerfile`. Core Git tree
`fb31d503c08b06a12f5cda2badb19d965ff76d4f` has 2647 listing entries; JSON tree
`a836c656b5dcd1114ef09ae92a960406f4e8fae7` has 12. Their manifests were generated
independently from exact Git objects using the documented invocation:

```sh
bash scripts/source-listing.sh /path/to/core.git 0cbb641e3e88d1616c2e8c1ff109c67c0985ddc6
bash scripts/source-listing.sh /path/to/json.git d1e3b0f5d0f3d3493c7dadd0bb54135507fcebd7
```

`common/check-source` verifies every extracted byte, path, directory and Git
mode. The separate `auxiliary.json` enumerates 73 released assets: exactly the
18 Unicode17/IDNA inputs, 53 manual pages, the empty manual stamp and version
header. It is a release-asset manifest, not a Git manifest. `prepare-source.py`
validates the entire auxiliary archive's names and object types, then copies
only those assets; missing, duplicate, changed, unsafe or conflicting entries
fail before writes. Release configure scripts, Makefiles and generated C files
are never copied over the Git tree.

The reviewed patch series removes mutable Unicode/manual download recipes and
sets the distinct **`2.4.ABIv5-keepia-foundation-v1`** ABI. Zero fuzz and zero
offset are required. Its patch digests and resulting source listing are recorded
before bootstrap. This ABI intentionally has **no lifetime capability**. #157
owns the different final `2.4.ABIv5-keepia-lifetime-v1` ABI, inherited descriptors,
ledger, DRAIN and complete final role profiles; A's image must not masquerade as
that output. No upstream version, config/storage version or protocol is changed.

Build only through `make images` (the checked local build route) or the checked
CI bake step. Non-download steps have `--network=none`. Autoreconf and the exact
`configure.args` use Lua5.4, OpenSSL3, sodium, zlib/LZ4/ZSTD, cap, ICU and PCRE2;
the pinned Git Unicode generator processes the released data. `WGET`/`RPCGEN`
are `/bin/false`. No networked bootstrap or automatic feature fallback is
allowed. The selected Debian packages use unchanged `keepia-apt-install`;
versions are recorded, not independently pinned. This is not a claim of
time-independent byte-for-byte reproducibility of Debian resolution.

Two build jobs compile the complete coherent executable/library/module graph.
Source-pinned compression, crypto/encrypted-stream and TLS unit checks run
offline during the build. The final stage contains the same-build programs and
modules, no vendor overlay, compiler, active sample config or loader injection.
Development headers, archives, libtool and pkg-config material are excluded.
Debug symbols are retained in their corresponding binaries; no untracked debug
artifact is needed. The installed byte inventory, configure output/header,
hardening evidence, patch/source manifests and separate build-package inventory
are under `/usr/share/doc/keepia-dovecot/build`. Runtime package provenance stays
in `/usr/share/keepia/packages.txt`. The install check resolves every installed
ELF and requires every selected program/module; dlopen/plugin initialization is
also exercised by the isolated native fixture.

## Runtime and tests

The entrypoint is `tini -- dovecot -F`, uid/gid1000, with pre-owned mail, index
and run directories. There is no runtime chown, setuid helper, file capability,
wrapper supervisor or generic active config. Root-owned loader configuration
names only `/usr/lib/dovecot`. Real role mounts and hard caps remain unchanged.
The health script validates its fixed IPv4 address and requires both IMAP and
LMTP protocol banners with bounded netcat calls, no credential or lifecycle
state access. An explicitly empty address is refused; only an unset address
defaults to fixture loopback. Its sequential probes avoid pipeline helpers.

The isolated `image-test.sh dovecot VERIFIED_ID` case uses network-none,
read-only root, no-new-privileges and only the SYS_CHROOT bounding capability.
Its synthetic loopback fixture uses 256MiB, two CPUs, pids64 and four bounded
8MiB tmpfs mounts, below the unchanged edge/store hard caps. It proves program,
module, loader, Lua5.4/provider, count-quota/local-userdb initialization, Argon
availability, protocol health (including stopped-service red), immutable-byte
missing-module rejection and the existing address helper under uid65534,
16MiB/pids16 and the production helper's 4KiB, mode0500 tmpfs mask. No authentication is granted by its Lua passdb. No production
#129 HTTP path is executed or reconstructed. Build/fixture costs are distinct
from production load measurements; these checks do not prove global native fit.

The provider fixture uses fixed root-owned image paths and preloads only the
adapter as `json`; native loader removal and invocation ownership are #157's
work. The adapter accepts a bounded ASCII quoted response token, or a closed
three/four-field request. Passwords reach it only after native base64 encoding:
all admitted raw non-NUL byte classes are preserved, including invalid UTF-8.
Username bytes are escaped without normalization; the existing Go receiver
retains its UTF-8 refusal. The native fixture checks escaped ASCII, malformed
escapes/Unicode/type/size/shape refusals, and base64 round-trips at1/72/1024 bytes.
Full strict outer response parsing, actual Go/native translation, existing129
vectors and production password compatibility remain #158's gate after129.

Logical request slices remain four16KiB plus8KiB userdb, 73728 bytes per admitted
request. Lua/provider/HTTP transient copies remain separately charged to the
singleton work owner (103596 bytes logical capacity); this adapter does not
pretend that Lua allocations live inside C request slices. Native allocator,
cancellation/retirement and hard memory/task evidence belong to157–159.

Offline checks (no Docker, database or network):

```sh
python3 images/dovecot/source_test.py
go test ./tools/release-sources
go vet ./tools/release-sources
bash -n scripts/image-test.sh
sh -n images/dovecot/build.sh images/dovecot/check-install images/dovecot/keepia-health
```

Deliberate wrong-source, wrong-mode, unsafe auxiliary entry, patch-drift and
health-result mutations must make their targeted offline tests fail. Native
AMD64/ARM64 builds, installed feature/health/provider checks and actual wrong
artifact/missing-module infrastructure negatives are mandatory CI evidence;
writing their recipe is not a passed build. New consumers use only an artifact
built, loaded and verified earlier in their job. The existing Go
`BenchmarkVerifyBounds` and vendor interoperability regression remain unchanged.

## Licenses and remaining gates

The upstream aggregate is MIT, LGPL-2.1-only, BSD-3-Clause, Unicode-3.0 and
public-domain exceptions as specified by its `COPYING`; the complete UnicodeV3
and BSD notices are retained there. `COPYING.MIT`, `COPYING.LGPL`, `AUTHORS` and
the provider's MIT license accompany the image. Detailed Debian source/license
attribution comes from the runtime SBOM. Source release entries include all
three checksum-pinned downloads and the Keepia commit containing patches,
manifest, adapter and build scripts; reconstruction uses that exact source.
The six-image/twelve-SBOM inventories stay closed and fail on missing inputs.
Preparing those inventories does not authorize a release.

Two independent implementation reviews, exact-head native checks and required
post-merge checks remain mandatory. #157 supplies lifetime semantics and final
both-role profiles; #158 owns the one production image/helper switch and agent
integration; #153, #147 and #154 retain their separate policy/activation proofs;
#159 retains full137/98 acceptance. All accepted mail/session/storage/quota
semantics, hard budgets, five security guarantees, Q-A1/Q-E1 decisions and130
credential fences remain unchanged.

Actual SPDX/source output is an acceptance gate, not a claim from policy
unit tests. After the reviewed foundation merges and main CI passes, run
the existing main-only release workflow in preparatory `dry_run: true`
mode under [the release runbook](process.md#releases). Verify its exact job
set, all twelve runtime/source SPDX documents, row config identities and
aggregate source/bundle checksums on the recorded commit. Keep #156 open
until that evidence and both successful main CI runs are complete. This
validation publishes no images, tag or release and does not complete the
milestone or any #157–159 runtime gate.
