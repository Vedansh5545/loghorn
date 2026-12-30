#!/bin/bash
# Moves the git tag "latest" to a stable release, for release.yml.
#
#   GH_REPO=owner/repo scripts/move-latest-tag.sh TAG COMMIT
#
# It writes moved=true to $GITHUB_OUTPUT once the tag is at COMMIT, also when it
# was there already: a re-run after someone moved it by hand passes.
#
# GitHub refuses a workflow's token a tag on a commit whose workflow files differ
# from the default branch's, so this tries a tag of another name there before
# it deletes the old "latest".

set -euo pipefail

tag=$1 commit=$2
refs=repos/$GH_REPO/git/refs
probe=latest-check

create() { gh api "$refs" -f "ref=refs/tags/$1" -f "sha=$commit" >/dev/null; }
remove() { gh api -X DELETE "$refs/tags/$1" >/dev/null; }

fail() {
	echo "::error::$1 Run this in a clone that has the tag $tag, then re-run the failed jobs: git push -f origin '$tag^{commit}:refs/tags/latest'"
	exit 1
}

# A late re-run isn't the latest release any more.
newest=$(gh api "repos/$GH_REPO/releases/latest" --jq .tag_name)
if [ "$newest" != "$tag" ]; then
	echo "::notice::The latest release is $newest, so the tag latest stays there."
	exit 0
fi

# gh prints an error's body on stdout, so a failure must not count as a commit.
if ! at=$(gh api "repos/$GH_REPO/git/ref/tags/latest" --jq .object.sha 2>/dev/null); then
	at=
fi

if [ "$at" != "$commit" ]; then
	if [ -n "$at" ]; then
		# A run that was killed can leave the probe.
		remove "$probe" 2>/dev/null || true
		create "$probe" || fail "GitHub refused a tag on $tag, so the tag latest is still at $at."
		remove "$probe" || echo "::warning::The tag $probe is left over: delete it."
		remove latest || fail "The tag latest could not be replaced: it is still at $at."
	fi
	create latest || fail "The tag latest could not be created: unless it still exists, the action at @latest does not work."
fi
echo "The tag latest is at $commit ($tag)."
echo moved=true >>"$GITHUB_OUTPUT"
