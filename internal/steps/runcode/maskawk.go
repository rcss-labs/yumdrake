package runcode

import (
	"fmt"
	"strings"
)

// maskAwk is the filter the start-up script puts between the code's output and
// the container's output when the step uses secrets. It is given the NAMES of
// the secret variables (-v names='A B') and reads their values from its own
// environment, so the script never holds a value. It replaces each value with
// *** in every line, and the base64 forms of it. It must agree with the
// runner's masker (secrets.go): the same needles, longest first.
//
// It runs under LC_ALL=C so that substr and length count bytes where the awk
// can. An awk that counts characters still masks the plain value; it skips the
// base64 forms of a value that has a character it cannot take the byte of.
const maskAwk = `function b64frag(s, k,    n, i, j, m, ch, byte, out, v, full, skip) {
  n = length(s)
  m = 0
  for (j = 0; j < k; j++) byte[m++] = 0
  for (i = 1; i <= n; i++) {
    ch = substr(s, i, 1)
    if (!(ch in ord)) return ""
    byte[m++] = ord[ch]
  }
  out = ""
  for (j = 0; j < m; j += 3) {
    v = byte[j] * 65536 + ((j + 1 < m) ? byte[j + 1] : 0) * 256 + ((j + 2 < m) ? byte[j + 2] : 0)
    out = out substr(B64, int(v / 262144) + 1, 1) substr(B64, int(v / 4096) % 64 + 1, 1) substr(B64, int(v / 64) % 64 + 1, 1) substr(B64, v % 64 + 1, 1)
  }
  full = int(8 * m / 6)
  skip = int((8 * k + 5) / 6)
  if (full <= skip) return ""
  return substr(out, skip + 1, full - skip)
}
function add(needle) {
  if (length(needle) >= 4) needles[++count] = needle
}
function addb64(piece,    k) {
  for (k = 0; k < 3; k++) add(b64frag(piece, k))
}
function addvalue(value,    parts, np, i, piece) {
  np = split(value, parts, "\n")
  for (i = 1; i <= np; i++) {
    piece = parts[i]
    sub(/\r$/, "", piece)
    if (length(piece) >= 4) {
      add(piece)
      addb64(piece)
    }
  }
  if (np > 1) addb64(value)
}
BEGIN {
  B64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
  for (i = 1; i < 256; i++) ord[sprintf("%c", i)] = i
  n = split(names, list, " ")
  for (i = 1; i <= n; i++) {
    value = ENVIRON[list[i]]
    if (value != "") addvalue(value)
  }
  for (i = 2; i <= count; i++) {
    key = needles[i]
    for (j = i - 1; j >= 1 && length(needles[j]) < length(key); j--) needles[j + 1] = needles[j]
    needles[j + 1] = key
  }
}
{
  line = $0
  for (i = 1; i <= count; i++) {
    out = ""
    while ((p = index(line, needles[i])) > 0) {
      out = out substr(line, 1, p - 1) "***"
      line = substr(line, p + length(needles[i]))
    }
    line = out line
  }
  print line
  fflush()
}
`

// maskDelimiter ends the here-document that holds maskAwk; the program does
// not contain it.
const maskDelimiter = "YD_MASK_AWK_END"

// maskProbe is a value the script masks as a self-test before the code runs:
// an awk that cannot run the program, or runs it wrongly, fails the task
// instead of letting the code run unmasked.
const maskProbe = "abcdEFGH"

// writeMaskSetup writes the part of the script that starts the filters. After
// it, the stdout and stderr of the code go to $yd_root/out and $yd_root/err and
// reach the container's stdout and stderr through the filters.
func writeMaskSetup(b *strings.Builder, names []string) {
	line := func(format string, args ...any) { fmt.Fprintf(b, format+"\n", args...) }
	list := quote(strings.Join(names, " "))
	line("command -v awk >/dev/null 2>&1 || yd_fail %d %s", StatusDownload, quote("the image has no awk, which a step that uses secrets needs to keep their values out of the log"))
	line("command -v mkfifo >/dev/null 2>&1 || yd_fail %d %s", StatusDownload, quote("the image has no mkfifo, which a step that uses secrets needs to keep their values out of the log"))
	line("cat > \"$yd_root/mask.awk\" <<'%s'", maskDelimiter)
	b.WriteString(maskAwk)
	line("%s", maskDelimiter)
	for _, name := range names {
		line("yd_value=${%s-}", name)
		line("[ \"${#yd_value}\" -ge %d ] || yd_fail %d %s", minSecretLength, StatusDownload,
			quote("the secret "+name+" is not set or is shorter than 4 characters, so it cannot be masked in the log"))
	}
	probe := maskProbe + "|" + base64Fragment(maskProbe, 0)
	line("yd_probe=$(printf '%%s\\n' %s | YD_PROBE=%s LC_ALL=C awk -v names=YD_PROBE -f \"$yd_root/mask.awk\") || yd_probe=",
		quote("a "+strings.ReplaceAll(probe, "|", " b ")+" c"), maskProbe)
	line("[ \"$yd_probe\" = 'a *** b *** c' ] || yd_fail %d %s", StatusDownload, quote("awk in the image cannot run the program that masks secrets in the log"))
	line("mkfifo \"$yd_root/out\" \"$yd_root/err\" || yd_fail %d %s", StatusDownload, quote("could not create the pipes that carry the code's output"))
	line("LC_ALL=C awk -v names=%s -f \"$yd_root/mask.awk\" <\"$yd_root/out\" &", list)
	line("yd_p1=$!")
	line("LC_ALL=C awk -v names=%s -f \"$yd_root/mask.awk\" <\"$yd_root/err\" >&2 &", list)
	line("yd_p2=$!")
}
