#!/bin/sh
# A stand-in for the terragrunt binary, for the script tests. It writes plan
# files and `show -json` output that are easy to recognise, and logs every call
# to $FAKE_TG_LOG as "<arguments> | <working directory>".
#
# Environment:
#   FAKE_TG_VERSION  what --version reports (default v1.0.2)
#   FAKE_TG_FAIL     plan, apply or output: that command fails
#   FAKE_TG_STALE    1: apply prints Terraform's stale plan error and fails
#   FAKE_TG_APPLIED  file that receives one "APPLIED <unit>: <plan file text>" line per applied plan
printf '%s | %s\n' "$*" "$(pwd)" >> "${FAKE_TG_LOG:?}"

if [ "${1:-}" = --version ]; then
	echo "terragrunt version ${FAKE_TG_VERSION:-v1.0.2}"
	exit 0
fi
[ "${1:-}" = run ] || { echo "fake terragrunt: unexpected command: $*" >&2; exit 64; }
[ "${TG_NON_INTERACTIVE:-}" = true ] || { echo "fake terragrunt: TG_NON_INTERACTIVE is not set" >&2; exit 65; }
shift

all=0 noauto=0
while [ $# -gt 0 ]; do
	case $1 in
	--all) all=1; shift ;;
	--non-interactive) shift ;;
	--no-auto-approve) noauto=1; shift ;;
	--parallelism) shift 2 ;;
	--) shift; break ;;
	*) break ;;
	esac
done
command=$1
shift

outdir= jsondir= planfile= jsonflag=0
while [ $# -gt 0 ]; do
	case $1 in
	--out-dir) outdir=$2; shift 2 ;;
	--json-out-dir) jsondir=$2; shift 2 ;;
	-out=*) planfile=${1#-out=}; shift ;;
	-json) jsonflag=1; shift ;;
	-*) shift ;;
	*) planfile=$1; shift ;;
	esac
done

fail_if() { [ "${FAKE_TG_FAIL:-}" = "$1" ] && { echo "Error: $1 failed (fake)" >&2; exit 1; }; return 0; }

stale() {
	if [ "${FAKE_TG_STALE:-}" = 1 ]; then
		echo "Error: Saved plan is stale" >&2
		echo "The given plan file can no longer be applied because the state was changed by another operation after the plan was created." >&2
		exit 1
	fi
}

units() { find . -name terragrunt.hcl -type f ! -path '*/.terragrunt-cache/*' | sed 's|^\./||; s|/\{0,1\}terragrunt\.hcl$||'; }

join() { if [ -z "$2" ]; then printf '%s' "$1"; else printf '%s/%s' "$1" "$2"; fi; }

case $command in
plan)
	fail_if plan
	if [ "$all" = 1 ]; then
		units | while IFS= read -r u; do
			mkdir -p "$(join "$outdir" "$u")" "$(join "$jsondir" "$u")"
			echo "PLAN ${u:-root} SECRETVALUE" > "$(join "$outdir" "$u")/tfplan.tfplan"
			echo "{\"unit\":\"${u:-root}\"}" > "$(join "$jsondir" "$u")/tfplan.json"
		done
	else
		[ -f terragrunt.hcl ] || { echo "fake terragrunt: no terragrunt.hcl here" >&2; exit 1; }
		echo "PLAN ${PWD##*/} SECRETVALUE" > "$planfile"
	fi
	echo "Plan: 1 to add, 0 to change, 0 to destroy."
	;;
show)
	[ "$jsonflag" = 1 ] || exit 66
	printf '{"plan":"%s"}\n' "$(cat "$planfile")"
	;;
apply)
	# run --all adds -auto-approve unless told not to; a unit without a saved plan would then apply unreviewed.
	if [ "$all" = 1 ] && [ "$noauto" != 1 ]; then echo "fake terragrunt: run --all apply without --no-auto-approve" >&2; exit 67; fi
	fail_if apply
	stale
	if [ "$all" = 1 ]; then
		for f in $(find "$outdir" -name tfplan.tfplan -type f); do
			rel=${f#"$outdir"/}
			echo "APPLIED ${rel%tfplan.tfplan}: $(cat "$f")" >> "${FAKE_TG_APPLIED:?}"
		done
	else
		echo "APPLIED ${PWD##*/}: $(cat "$planfile")" >> "${FAKE_TG_APPLIED:?}"
	fi
	echo "Apply complete! Resources: 1 added, 0 changed, 0 destroyed."
	;;
output)
	fail_if output
	echo '{"vpc_id":{"sensitive":false,"type":"string","value":"vpc-123"}}'
	;;
*)
	echo "fake terragrunt: unexpected subcommand $command" >&2
	exit 64
	;;
esac
