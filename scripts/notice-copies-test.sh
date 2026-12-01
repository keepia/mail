#!/bin/sh
# The images/ build context cannot reach the repository root, so
# images/common/ holds copies of LICENSE and NOTICE (#16). This fails when a
# copy differs from the original. No Docker, no network.
set -eu
cd "$(dirname "$0")/.."
for f in LICENSE NOTICE; do
	cmp "$f" "images/common/$f" || {
		echo "FAIL images/common/$f differs from $f: copy it again" >&2
		exit 1
	}
done
echo "ok   images/common/LICENSE and NOTICE equal the repository's"
