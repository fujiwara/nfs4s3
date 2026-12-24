#!/usr/bin/env python3
"""Draws the charts of docs/comparison.md into docs/img/.

    python3 bench/charts.py

The numbers are those of docs/bench-results.md: nfs4s3 with --async all of
2026-12-24, the rest of 2026-12-22 and 2026-12-23; the takeover is that of
2026-12-20. nfs4s3 is drawn in blue, what it is
compared with in grey; every bar is labelled with its system and its value.
"""
import html
import os

OURS, OTHERS = "#257de0", "#8f8f8f"
TEXT, SECONDARY, GRID, SURFACE = "#191919", "#666666", "#e4e4e4", "#ffffff"
FONT = "system-ui, -apple-system, 'Segoe UI', Helvetica, Arial, sans-serif"
WIDTH, LABELS, RIGHT = 760, 250, 90
BAR, GAP = 18, 9


def number(v):
    return f"{v:,.0f}" if v >= 10 else f"{v:g}"


def better(a, y, longer):
    """An arrow that says which way is better, with the word, from a on."""
    word = "longer is better" if longer else "shorter is better"
    if longer:
        arrow = f'M{a},{y} h22 M{a + 16},{y - 5} l7,5 l-7,5'
    else:
        arrow = f'M{a + 23},{y} h-22 M{a + 7},{y - 5} l-7,5 l7,5'
    return (f'<path d="{arrow}" fill="none" stroke="{OURS}" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/>'
            f'<text x="{a + 30}" y="{y + 4.5}" font-size="12.5" font-weight="600" fill="{TEXT}">{word}</text>')


def chart(name, title, subtitle, panels, longer):
    """panels: (heading, [(label, value, ours, shown or None)]). longer says
    whether a longer bar is the better one."""
    out = []
    y = 30
    out.append(f'<text x="16" y="{y}" font-size="17" font-weight="600" fill="{TEXT}">{html.escape(title)}</text>')
    y += 20
    out.append(f'<text x="16" y="{y}" font-size="12.5" fill="{SECONDARY}">{html.escape(subtitle)}</text>')
    y += 14
    plot = WIDTH - LABELS - RIGHT
    for heading, rows in panels:
        y += 26
        out.append(f'<text x="16" y="{y}" font-size="13.5" font-weight="600" fill="{TEXT}">{html.escape(heading)}</text>')
        if longer:
            # At the long end of the bars.
            out.append(better(WIDTH - 134, y - 4.5, True))
        else:
            # At the short end, where the bars begin, on a line of its own:
            # the heading may reach that far.
            y += 19
            out.append(better(LABELS, y - 4.5, False))
        y += 10
        top = y
        most = max(v for _, v, _, _ in rows)
        height = len(rows) * (BAR + GAP)
        out.append(f'<line x1="{LABELS}" y1="{top}" x2="{LABELS}" y2="{top + height}" stroke="{GRID}"/>')
        for label, value, ours, shown in rows:
            w = max(2, plot * value / most)
            mid = y + GAP / 2 + BAR / 2
            weight = ' font-weight="600"' if ours else ""
            out.append(f'<text x="{LABELS - 10}" y="{mid + 4.5}" font-size="13" text-anchor="end" fill="{TEXT}"{weight}>{html.escape(label)}</text>')
            r = min(4, w)
            x0, y0 = LABELS, y + GAP / 2
            out.append(f'<path d="M{x0},{y0} h{w - r:.1f} a{r},{r} 0 0 1 {r},{r} v{BAR - 2 * r} a{r},{r} 0 0 1 -{r},{r} h-{w - r:.1f} z" fill="{OURS if ours else OTHERS}"/>')
            out.append(f'<text x="{LABELS + w + 7:.1f}" y="{mid + 4.5}" font-size="13" fill="{TEXT}"{weight}>{html.escape(shown or number(value))}</text>')
            y += BAR + GAP
    y += 18
    svg = (f'<svg xmlns="http://www.w3.org/2000/svg" width="{WIDTH}" height="{y}" viewBox="0 0 {WIDTH} {y}" font-family="{FONT}">\n'
           f'<rect width="{WIDTH}" height="{y}" fill="{SURFACE}"/>\n' + "\n".join(out) + "\n</svg>\n")
    with open(os.path.join(os.path.dirname(__file__), "..", "docs", "img", name), "w") as f:
        f.write(svg)


chart("durable-writes.svg",
      "Writes that are safe when acknowledged",
      "4 KiB at random places of a file, fsync after each. Writes per second.",
      [("One writer", [
          ("nfs4s3", 24, True, None),
          ("ZeroFS, sync_writes", 4, False, None),
          ("Amazon EFS", 115, False, None),
          ("Linux NFS server on gp3, one zone", 351, False, None)]),
       ("16 writers", [
          ("nfs4s3", 166, True, None),
          ("nfs4s3, --commit-pipeline 8", 269, True, None),
          ("ZeroFS, sync_writes", 14, False, None),
          ("Amazon EFS", 1839, False, None),
          ("Linux NFS server on gp3, one zone", 2630, False, None)])],
      longer=True)

chart("early-writes.svg",
      "Writes that are acknowledged before S3 has them",
      "The same job. A crash of the server can lose what was acknowledged. Writes per second.",
      [("One writer", [
          ("nfs4s3, --async all", 3556, True, None),
          ("ZeroFS over NFS", 431, False, None),
          ("ZeroFS over 9P", 4, False, None),
          ("Linux NFS server on gp3, async", 5457, False, None)]),
       ("16 writers", [
          ("nfs4s3, --async all", 14851, True, None),
          ("ZeroFS over NFS", 1880, False, None),
          ("ZeroFS over 9P", 17, False, None),
          ("Linux NFS server on gp3, async", 48122, False, None)])],
      longer=True)

chart("sequential.svg",
      "Large files",
      "A file of 8 GiB in blocks of 1 MiB (128 MiB where every change waits for S3). MiB per second.",
      [("Written, one job", [
          ("nfs4s3", 162, True, None),
          ("nfs4s3, --async all", 238, True, None),
          ("ZeroFS, sync_writes", 7, False, None),
          ("ZeroFS over NFS", 193, False, None),
          ("Amazon EFS", 557, False, None),
          ("Mountpoint for S3", 1045, False, None),
          ("Linux NFS server on gp3", 126, False, None)]),
       ("Read from storage, one job", [
          ("nfs4s3", 240, True, "226–253"),
          ("ZeroFS over NFS", 132, False, None),
          ("Amazon EFS", 153, False, None),
          ("Mountpoint for S3", 1171, False, None),
          ("Linux NFS server on gp3", 127, False, None)]),
       ("Read from storage, four jobs", [
          ("nfs4s3", 452, True, "414–490"),
          ("ZeroFS over NFS", 129, False, None),
          ("Amazon EFS", 550, False, None),
          ("Mountpoint for S3", 1085, False, None),
          ("Linux NFS server on gp3", 127, False, None)])],
      longer=True)

chart("tree.svg",
      "A source tree: Linux 6.8, 85,000 files",
      "Seconds. All but EFS acknowledge before the change is in S3 or on the volume.",
      [("Unpacking the archive", [
          ("nfs4s3, --async all", 230, True, None),
          ("ZeroFS over NFS", 462, False, None),
          ("ZeroFS over 9P", 306, False, None),
          ("Amazon EFS", 1622, False, None),
          ("Linux NFS server on gp3, async", 115, False, None)]),
       ("git add of all files", [
          ("nfs4s3, --async all", 528, True, None),
          ("ZeroFS over NFS", 798, False, None),
          ("ZeroFS over 9P", 1348, False, None),
          ("Amazon EFS", 1548, False, None),
          ("Linux NFS server on gp3, async", 183, False, None)]),
       ("git status", [
          ("nfs4s3, --async all", 7.7, True, "7.7"),
          ("ZeroFS over NFS", 53.5, False, "54"),
          ("ZeroFS over 9P", 38.7, False, "39"),
          ("Amazon EFS", 12.5, False, "12.5"),
          ("Linux NFS server on gp3, async", 3.7, False, "3.7")]),
       ("Removing the tree", [
          ("nfs4s3, --async all", 141, True, None),
          ("ZeroFS over NFS", 170, False, None),
          ("ZeroFS over 9P", 185, False, None),
          ("Amazon EFS", 649, False, None),
          ("Linux NFS server on gp3, async", 36, False, None)])],
      longer=False)

chart("takeover.svg",
      "Replacing the server",
      "Seconds from the kill of the server.",
      [("Until the new server answers: metadata database of 1.4 GB, no client", [
          ("nfs4s3, started again", 38, True, "29–47"),
          ("nfs4s3, a standby takes over", 0.5, True, "0.5")]),
       ("Until a Linux client that reads and writes goes on: small database", [
          ("nfs4s3, started again", 3.1, True, "3.1"),
          ("nfs4s3, a standby takes over", 3.3, True, "3.3")])],
      longer=False)
