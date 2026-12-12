#!/usr/bin/env bash
# Picks the first candidate IPv4 subnet that overlaps no network in a list of networks in use.
set -euo pipefail

usage() {
	cat <<'USAGE'
Usage:
  scripts/pick-subnet.sh [--taken FILE] CANDIDATE...
  scripts/pick-subnet.sh -h | --help

Reads the networks in use, one "NAME CIDR" per line, from FILE, or from standard input when --taken is
omitted or FILE is "-". Blank lines and IPv6 networks are ignored. Each CANDIDATE is an IPv4 CIDR, such as
172.29.77.0/24.

Prints the first candidate that overlaps no network in use:
  subnet=<cidr>
  address=<network address + 10>
For each candidate skipped, prints "pick-subnet: <candidate> overlaps <name> (<cidr>)" to standard error.

Exit codes: 0 a subnet was picked, 1 every candidate overlaps a network in use,
2 usage error (no candidates, bad option, unreadable file, invalid CIDR).
USAGE
}

taken_file="-"
candidates=()
while [ "$#" -gt 0 ]; do
	case "$1" in
	-h | --help)
		usage
		exit 0
		;;
	--taken)
		if [ "$#" -lt 2 ]; then
			echo "--taken needs a file" >&2
			usage >&2
			exit 2
		fi
		taken_file="$2"
		shift 2
		;;
	-*)
		echo "unknown option: $1" >&2
		usage >&2
		exit 2
		;;
	*)
		candidates+=("$1")
		shift
		;;
	esac
done

if [ "${#candidates[@]}" -eq 0 ]; then
	echo "no candidate subnets given" >&2
	usage >&2
	exit 2
fi
if [ "$taken_file" != "-" ] && { [ ! -f "$taken_file" ] || [ ! -r "$taken_file" ]; }; then
	echo "cannot read $taken_file" >&2
	exit 2
fi

if [ "$taken_file" = "-" ]; then
	taken_file=/dev/stdin
fi

# The overlap math is done by Python's ipaddress module; -I ignores the environment and the current directory.
python3 -I -c '
import ipaddress
import sys

def die(message):
    sys.stderr.write("pick-subnet: " + message + "\n")
    sys.exit(2)

def ipv4_network(text, what):
    try:
        network = ipaddress.ip_network(text, strict=True)
    except ValueError as error:
        die("invalid " + what + " " + repr(text) + ": " + str(error))
    if network.version != 4:
        die(what + " " + text + " is not an IPv4 subnet")
    return network

candidates = [(text, ipv4_network(text, "candidate")) for text in sys.argv[1:]]

taken = []
for number, line in enumerate(sys.stdin, 1):
    fields = line.split()
    if not fields:
        continue
    if len(fields) != 2:
        die("line " + str(number) + " of the taken networks is not NAME CIDR")
    try:
        network = ipaddress.ip_network(fields[1], strict=False)  # Docker normalises subnets, but this input is not ours to trust
    except ValueError as error:
        die("invalid network on line " + str(number) + " " + repr(fields[1]) + ": " + str(error))
    if network.version == 4:
        taken.append((fields[0], network))

for text, candidate in candidates:
    clash = None
    for name, network in taken:
        if candidate.overlaps(network):
            clash = (name, network)
            break
    if clash is None:
        print("subnet=" + str(candidate))
        print("address=" + str(candidate.network_address + 10))
        sys.exit(0)
    sys.stderr.write("pick-subnet: " + text + " overlaps " + clash[0] + " (" + str(clash[1]) + ")\n")

sys.exit(1)
' "${candidates[@]}" <"$taken_file"
