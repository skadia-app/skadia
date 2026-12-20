# Parser for .githooks/guard-scan. Turns git diff or git diff-tree output into
# record files inside the directory named by ENVIRON["GUARD_OUT"].
#
# Variables (-v):
#   mode   strict   output of `git diff --cached` / `git diff-tree` produced with
#                   --raw --numstat -p -U3 (paths from the raw records only,
#                   hunks consumed by the counts of their @@ header). The
#                   n-th patch section belongs to the n-th raw record, except
#                   for a type change (status T), which has one raw
#                   record and two sections (removal, then addition).
#          tolerant hand-written or legacy unified diff (--diff-file)
#   scope  id of the implicit first commit ("staged" or "diff"); empty when
#          the input carries commit marker lines ("guard-commit <id> <parent...>")
#
# Output files:
#   commits.tsv  cidx \t commit id
#   files.tsv    fidx \t cidx \t status \t old mode \t new mode \t new blob
#                \t binary(0/1) \t quoted(0/1) \t lower-case basename \t path
#   lines.meta   fidx \t new line number      (one row per added line)
#   lines.txt    added line text              (same row order as lines.meta)
#   rlines.meta  fidx \t old line number      (one row per removed line;
#                strict mode only, empty in tolerant mode)
#   rlines.txt   removed line text            (same row order as rlines.meta)
#   oldblobs.tsv fidx \t old blob             (strict mode only)
#   ctx.meta     fidx \t new line number \t old line number (one row per
#                context line of a hunk; strict mode only)
#   ctx.txt      context line text            (same row order as ctx.meta)
#   post.tsv     fidx \t new line number \t a|c \t row (the lines of the
#                resulting file that the hunks show, in file order: added
#                line or context line, with its row in lines.* or ctx.*;
#                strict mode only)
#   pre.tsv      fidx \t old line number \t r|c \t row (the lines of the
#                previous file that the hunks show: removed line or context
#                line, row in rlines.* or ctx.*; strict mode only)
#
# Exit status 0 on success, 3 on a parse error (message on stderr).
#
# Portability: no interval expressions, no gawk extensions; run with
# LC_ALL=C so that lengths and case folding are byte based.

BEGIN {
    out = ENVIRON["GUARD_OUT"]
    if (out == "") fail("GUARD_OUT is not set")
    if (mode != "strict" && mode != "tolerant") fail("unknown mode " mode)
    F_COMMITS = out "/commits.tsv"
    F_FILES = out "/files.tsv"
    F_META = out "/lines.meta"
    F_TEXT = out "/lines.txt"
    F_RMETA = out "/rlines.meta"
    F_RTEXT = out "/rlines.txt"
    F_OLDB = out "/oldblobs.tsv"
    F_CMETA = out "/ctx.meta"
    F_CTEXT = out "/ctx.txt"
    F_POST = out "/post.tsv"
    F_PRE = out "/pre.tsv"
    F_HUNKCTX = out "/hunk.ctx"
    printf "" > F_COMMITS
    printf "" > F_FILES
    printf "" > F_META
    printf "" > F_TEXT
    printf "" > F_RMETA
    printf "" > F_RTEXT
    printf "" > F_OLDB
    printf "" > F_CMETA
    printf "" > F_CTEXT
    printf "" > F_POST
    printf "" > F_PRE
    printf "" > F_HUNKCTX
    nadd = 0
    nrem = 0
    nctx = 0
    ncommit = 0
    nfile = 0
    have_commit = 0
    state = "pre"
    if (scope != "") start_commit(scope)
    else comparisons = out "/comparisons"
}

function fail(msg) {
    printf "guard-scan.awk: %s (input line %d)\n", msg, NR > "/dev/stderr"
    failed = 1
    exit 3
}

function lower_base(p,    i, b) {
    b = p
    i = index(b, "/")
    while (i > 0) {
        b = substr(b, i + 1)
        i = index(b, "/")
    }
    return tolower(b)
}

function start_commit(id) {
    finish_commit()
    # One commit index, distinct file indices for its two comparisons.
    if (id != last_id) {
        print ++ncommit "\t" id > F_COMMITS
        last_id = id
    }
    have_commit = 1
    nraw = 0
    nnum = 0
    nrec = 0
    tpend = 0
    fbase = nfile
    cur = 0
    state = "pre"
}

# Writes the buffered file records of the current commit (strict mode) and
# verifies that raw records, numstat records and patch sections line up.
function finish_commit(    k) {
    if (!have_commit) return
    if (state == "hunk" && (rem_old > 0 || rem_new > 0)) {
        if (mode == "strict") fail("hunk ended before its line counts were consumed")
    }
    if (mode == "strict") {
        if (state == "header") fail("patch section without content")
        if (nnum != nraw) fail("numstat records (" nnum ") do not match raw records (" nraw ")")
        if (tpend) fail("type change without its second patch section")
        if (nrec != nraw) fail("patch sections (" nrec ") do not match raw records (" nraw ")")
        for (k = 1; k <= nraw; k++) {
            # A type change has two patch sections but a single total.
            # Binary numstat records carry no line counts.
            if (!n_bin[k] && (left_add[k] != 0 || left_rem[k] != 0))
                fail("numstat line counts do not match patch for record " k)
            print (fbase + k) "\t" ncommit "\t" r_status[k] "\t" r_omode[k] "\t" r_nmode[k] "\t" r_blob[k] "\t" n_bin[k] "\t" r_quoted[k] "\t" lower_base(r_path[k]) "\t" r_path[k] > F_FILES
            print (fbase + k) "\t" r_oblob[k] > F_OLDB
        }
        nfile = fbase + nraw
    }
    have_commit = 0
}

# Parses "-a[,b]" / "+c[,d]" ranges. Sets RS_START and RS_COUNT.
function split_range(s,    p) {
    if (s !~ /^[0-9]+(,[0-9]+)?$/) return 0
    p = index(s, ",")
    if (p > 0) {
        RS_START = substr(s, 1, p - 1) + 0
        RS_COUNT = substr(s, p + 1) + 0
    } else {
        RS_START = s + 0
        RS_COUNT = 1
    }
    return 1
}

# Parses "@@ -a[,b] +c[,d] @@[ context]". Sets h_ostart, h_ocnt, h_nstart, h_ncnt.
function parse_hunk(line,    rest, p, oldr, newr) {
    if (substr(line, 1, 4) != "@@ -") return 0
    rest = substr(line, 5)
    p = index(rest, " +")
    if (p == 0) return 0
    oldr = substr(rest, 1, p - 1)
    rest = substr(rest, p + 2)
    p = index(rest, " @@")
    if (p == 0) return 0
    newr = substr(rest, 1, p - 1)
    if (!split_range(oldr)) return 0
    h_ostart = RS_START
    h_ocnt = RS_COUNT
    if (!split_range(newr)) return 0
    h_nstart = RS_START
    h_ncnt = RS_COUNT
    return 1
}

function emit_added(text) {
    ln++
    print cur "\t" ln > F_META
    print text > F_TEXT
    nadd++
    if (mode == "strict") {
        left_add[nrec]--
        print cur "\t" ln "\ta\t" nadd > F_POST
    }
}

function emit_removed(text) {
    oln++
    print cur "\t" oln > F_RMETA
    print text > F_RTEXT
    nrem++
    left_rem[nrec]--
    print cur "\t" oln "\tr\t" nrem > F_PRE
}

# A context line belongs to the previous and to the resulting file.
function emit_context(text) {
    ln++
    oln++
    nctx++
    print cur "\t" ln "\t" oln > F_CMETA
    print text > F_CTEXT
    print cur "\t" ln "\tc\t" nctx > F_POST
    print cur "\t" oln "\tc\t" nctx > F_PRE
}

# Decodes a C-quoted path as git prints it ("b/t\303\244t.md"). Returns the
# quoted form unchanged when the decoded path would contain a control
# character, so that record files stay one path per line.
function unquote_path(q,    s, o, i, c, n, d, ctrl) {
    s = substr(q, 2, length(q) - 2)
    o = ""
    ctrl = 0
    for (i = 1; i <= length(s); i++) {
        c = substr(s, i, 1)
        if (c != "\\") {
            o = o c
            continue
        }
        i++
        c = substr(s, i, 1)
        if (c ~ /[0-7]/) {
            n = c + 0
            for (d = 1; d < 3 && substr(s, i + 1, 1) ~ /[0-7]/; d++) {
                i++
                n = n * 8 + substr(s, i, 1)
            }
            if (n < 32 || n == 127) ctrl = 1
            o = o sprintf("%c", n)
        } else if (c == "\"" || c == "\\") {
            o = o c
        } else {
            ctrl = 1
        }
    }
    if (ctrl) return q
    return o
}

# ---------------------------------------------------------------------------
# tolerant mode: legacy behaviour for hand-written diffs. The path comes from
# "+++ b/<path>" headers; hunks are consumed by their counts while counts
# remain, so content lines that look like headers stay content.
# ---------------------------------------------------------------------------
function tolerant_header(line,    p, c) {
    if (substr(line, 1, 11) == "diff --git ") {
        cur = 0
        return
    }
    if (line == "+++ /dev/null" || substr(line, 1, 14) == "+++ /dev/null\t") {
        cur = 0
        return
    }
    if (substr(line, 1, 6) == "+++ b/" || substr(line, 1, 7) == "+++ \"b/") {
        p = substr(line, 5)
        if (substr(p, 1, 1) == "\"") {
            p = unquote_path(p)
            if (substr(p, 1, 1) != "\"") p = substr(p, 3)
        } else {
            p = substr(p, 3)
            # git appends a tab to header paths that contain a space
            if (substr(p, length(p), 1) == "\t") p = substr(p, 1, length(p) - 1)
        }
        nfile++
        cur = nfile
        print cur "\t" ncommit "\t?\t-\t-\t-\t0\t0\t" lower_base(p) "\t" p > F_FILES
        print "H\t" cur > F_HUNKCTX
        ln = 0
        return
    }
    if (substr(line, 1, 3) == "@@ ") {
        if (parse_hunk(line)) {
            ln = h_nstart - 1
            rem_old = h_ocnt
            rem_new = h_ncnt
            if (cur > 0) print "H\t" cur > F_HUNKCTX
            if (rem_old > 0 || rem_new > 0) state = "hunk"
        }
        return
    }
    if (cur == 0) return
    c = substr(line, 1, 1)
    if (c == "+") {
        if (substr(line, 1, 3) == "+++") return
        emit_added(substr(line, 2))
        print "A\t" cur "\t" nadd "\t" substr(line, 2) > F_HUNKCTX
        return
    }
    if (c == "-") return
    ln++
    print "C\t" cur "\t0\t" (c == " " ? substr(line, 2) : line) > F_HUNKCTX
}

function tolerant_line(line,    c) {
    if (state == "hunk") {
        c = substr(line, 1, 1)
        if (c == "+") {
            if (cur > 0) {
                emit_added(substr(line, 2))
                print "A\t" cur "\t" nadd "\t" substr(line, 2) > F_HUNKCTX
            }
            if (rem_new > 0) rem_new--
        } else if (c == "-") {
            if (rem_old > 0) rem_old--
        } else if (c == " ") {
            ln++
            if (cur > 0) print "C\t" cur "\t0\t" substr(line, 2) > F_HUNKCTX
            if (rem_old > 0) rem_old--
            if (rem_new > 0) rem_new--
        } else if (c == "\\") {
            # "\ No newline at end of file" refers to the previous line
        } else {
            state = "pre"
            tolerant_header(line)
            return
        }
        if (rem_old <= 0 && rem_new <= 0) state = "pre"
        return
    }
    tolerant_header(line)
}

# ---------------------------------------------------------------------------
# strict mode
# ---------------------------------------------------------------------------
function raw_record(line,    t, meta, path, n, f) {
    if (substr(line, 1, 2) == "::") fail("combined raw record not supported")
    t = index(line, "\t")
    if (t == 0) fail("raw record without path")
    meta = substr(line, 2, t - 2)
    path = substr(line, t + 1)
    n = split(meta, f, " ")
    if (n != 5) fail("unexpected raw record")
    if (f[5] !~ /^[ADMTUX]$/) fail("unexpected raw status " f[5])
    if (index(path, "\t") > 0) fail("unexpected tab in raw path")
    nraw++
    r_omode[nraw] = f[1]
    r_nmode[nraw] = f[2]
    r_oblob[nraw] = f[3]
    r_blob[nraw] = f[4]
    r_status[nraw] = f[5]
    r_path[nraw] = path
    r_quoted[nraw] = (substr(path, 1, 1) == "\"") ? 1 : 0
}

function numstat_record(line,    f) {
    nnum++
    if (split(line, f, "\t") != 3 || nnum > nraw || "x" f[3] != "x" r_path[nnum])
        fail("numstat path does not match raw record " nnum)
    if ((f[1] == "-") != (f[2] == "-")) fail("inconsistent binary numstat record")
    n_bin[nnum] = (f[1] == "-")
    left_add[nnum] = f[1] + 0
    left_rem[nnum] = f[2] + 0
}

function start_section() {
    if (state == "header") fail("patch section without content")
    state = "header"
    if (tpend) {
        # second section of a type change: the same raw record
        tpend = 0
    } else {
        nrec++
        if (nrec > nraw) fail("patch section without raw record")
        tpend = (r_status[nrec] == "T") ? 1 : 0
    }
    cur = fbase + nrec
    ln = 0
}

function strict_line(line,    c) {
    if (state == "hunk") {
        c = substr(line, 1, 1)
        if (c == "+" && rem_new > 0) {
            emit_added(substr(line, 2))
            rem_new--
        } else if (c == "-" && rem_old > 0) {
            emit_removed(substr(line, 2))
            rem_old--
        } else if (c == " " && rem_old > 0 && rem_new > 0) {
            emit_context(substr(line, 2))
            rem_old--
            rem_new--
        } else if (c == "\\") {
            return
        } else {
            fail("hunk line does not match its header counts")
        }
        if (rem_old == 0 && rem_new == 0) state = "after"
        return
    }

    if (substr(line, 1, 13) == "guard-commit ") {
        if (scope != "") fail("unexpected commit marker")
        sub(/ $/, "", line)
        if ((getline expected < comparisons) != 1 || substr(line, 14) != expected)
            fail("unexpected commit or parent in range comparison")
        split(expected, ids, " ")
        start_commit(ids[1])
        return
    }
    if (!have_commit) fail("diff output before the first commit marker")

    if (state == "pre") {
        c = substr(line, 1, 1)
        if (c == ":") { raw_record(line); return }
        if (line ~ /^(-|[0-9]+)\t(-|[0-9]+)\t/) { numstat_record(line); return }
        if (line == "") return
        if (substr(line, 1, 11) == "diff --git ") { start_section(); return }
        fail("unexpected line before the first patch section")
    }

    if (substr(line, 1, 11) == "diff --git ") { start_section(); return }
    if (substr(line, 1, 7) == "diff --") fail("unsupported diff format")
    if (state == "header") state = "sec"
    if (substr(line, 1, 3) == "@@ ") {
        if (!parse_hunk(line)) fail("malformed hunk header")
        ln = h_nstart - 1
        oln = h_ostart - 1
        rem_old = h_ocnt
        rem_new = h_ncnt
        state = (rem_old > 0 || rem_new > 0) ? "hunk" : "after"
        return
    }
    if (state == "after") {
        if (substr(line, 1, 1) == "\\") return
        fail("unexpected line after a hunk")
    }
    # state "sec": extended header lines of the current section
    # (mode, index, ---/+++, "Binary files ... differ").
}

{
    if (mode == "strict") strict_line($0)
    else tolerant_line($0)
}

END {
    if (failed) exit 3
    finish_commit()
    if (comparisons != "" && (getline expected < comparisons) != 0) fail("incomplete range comparison")
    if (failed) exit 3
    close(F_COMMITS)
    close(F_FILES)
    close(F_META)
    close(F_TEXT)
    close(F_RMETA)
    close(F_RTEXT)
    close(F_OLDB)
    close(F_CMETA)
    close(F_CTEXT)
    close(F_POST)
    close(F_PRE)
}
