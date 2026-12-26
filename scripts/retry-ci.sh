#!/usr/bin/env sh
# Rerun a ci run that failed only because a job never got a runner, until it passes
# or has been tried three times. Usage: retry-ci.sh <run-id>
#
# Such a job is cancelled before its first step. Anything else is a real result and
# is left alone. Writes passed=true to $GITHUB_OUTPUT if a rerun passes.
set -eu

run="repos/$GITHUB_REPOSITORY/actions/runs/$1"
max_attempts=3
poll=${RETRY_POLL_SECONDS:-30}
last=0 # the newest attempt already dealt with

while :; do
	# A failed request is tried again; the job's time limit ends a lasting outage.
	state=$(gh api "$run" --jq '"\(.status) \(.conclusion) \(.run_attempt) \(.head_branch) \(.head_sha)"') || state=
	# shellcheck disable=SC2086 # split into fields on purpose
	set -- $state
	# Right after a rerun is requested, the previous attempt can still be reported.
	if [ "${1:-}" != completed ] || [ "$3" -le "$last" ]; then
		sleep "$poll"
		continue
	fi
	conclusion=$2 attempt=$3 branch=$4 commit=$5

	if [ "$conclusion" = success ]; then
		echo "passed on attempt $attempt"
		echo "passed=true" >>"${GITHUB_OUTPUT:-/dev/null}"
		exit 0
	fi

	jobs=$(gh api "$run/jobs?per_page=100" --jq '
		def no_runner: .conclusion == "cancelled" and (.steps | length) == 0 and (.runner_name // "") == "";
		[.jobs[] | select(.conclusion != "success" and .conclusion != "skipped")]
		| "\(map(select(no_runner)) | length) \(map(select(no_runner | not)) | length)"')
	if [ "$conclusion" != failure ] || [ "${jobs% *}" -eq 0 ] || [ "${jobs#* }" -ne 0 ]; then
		echo "attempt $attempt ended as $conclusion, not for lack of a runner; leaving it"
		exit 0
	fi
	# Rerunning an old commit would cancel the run of the newer one.
	if [ "$(gh api "repos/$GITHUB_REPOSITORY/commits/$branch" --jq .sha)" != "$commit" ]; then
		echo "$branch has moved on from $commit; leaving it"
		exit 0
	fi
	if [ "$attempt" -ge "$max_attempts" ]; then
		echo "::error::no runner after $attempt attempts; rerun ci by hand later"
		exit 1
	fi

	echo "attempt $attempt never got a runner; rerunning"
	gh api -X POST "$run/rerun-failed-jobs" >/dev/null
	last=$attempt
done
