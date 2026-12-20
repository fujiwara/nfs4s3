#!/usr/bin/env python3
"""Draws the charts of docs/comparison.md into docs/img/.

    python3 bench/charts.py

The numbers are those of docs/bench-results.md: nfs4s3 as measured on
2026-12-20, the others on 2026-12-18. nfs4s3 is drawn in blue, what it is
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
          ("nfs4s3", 25, True, None),
          ("ZeroFS, sync_writes", 3, False, None),
          ("Amazon EFS", 116, False, None),
          ("EBS gp3, one zone", 376, False, None)]),
       ("16 writers", [
          ("nfs4s3", 167, True, None),
          ("nfs4s3, --commit-pipeline 8", 267, True, None),
          ("ZeroFS, sync_writes", 12, False, None),
          ("Amazon EFS", 1865, False, None),
          ("EBS gp3, one zone", 2647, False, None)])],
      longer=True)

chart("early-writes.svg",
      "Writes that are acknowledged before S3 has them",
      "The same job. A crash of the server can lose what was acknowledged. Writes per second.",
      [("One writer", [
          ("nfs4s3, --async all", 2372, True, None),
          ("ZeroFS over NFS", 489, False, None),
          ("ZeroFS over 9P", 4, False, None)]),
       ("16 writers", [
          ("nfs4s3, --async all", 4432, True, None),
          ("ZeroFS over NFS", 1768, False, None),
          ("ZeroFS over 9P", 19, False, None)])],
      longer=True)

chart("sequential.svg",
      "Large files",
      "A file of 8 GiB in blocks of 1 MiB (128 MiB where every change waits for S3). MiB per second.",
      [("Written, one job", [
          ("nfs4s3", 162, True, None),
          ("nfs4s3, --async all", 269, True, None),
          ("ZeroFS, sync_writes", 8, False, None),
          ("ZeroFS over NFS", 203, False, None),
          ("Amazon EFS", 462, False, None),
          ("Mountpoint for S3", 977, False, None),
          ("EBS gp3, one zone", 126, False, None)]),
       ("Read from storage, one job", [
          ("nfs4s3", 283, True, None),
          ("ZeroFS over NFS", 128, False, "106–150"),
          ("Amazon EFS", 169, False, None),
          ("Mountpoint for S3", 1114, False, None),
          ("EBS gp3, one zone", 127, False, None)]),
       ("Read from storage, four jobs", [
          ("nfs4s3", 545, True, None),
          ("ZeroFS over NFS", 132, False, "125–138"),
          ("Amazon EFS", 542, False, None),
          ("Mountpoint for S3", 1117, False, None),
          ("EBS gp3, one zone", 127, False, None)])],
      longer=True)

chart("tree.svg",
      "A source tree: Linux 6.8, 85,000 files",
      "Seconds. nfs4s3 and ZeroFS acknowledge before S3 has the change here; EFS does not.",
      [("Unpacking the archive", [
          ("nfs4s3, --async all", 224, True, None),
          ("ZeroFS over NFS", 497, False, None),
          ("ZeroFS over 9P", 299, False, None),
          ("Amazon EFS", 1569, False, None)]),
       ("git add of all files", [
          ("nfs4s3, --async all", 515, True, None),
          ("ZeroFS over NFS", 875, False, None),
          ("ZeroFS over 9P", 1332, False, None),
          ("Amazon EFS", 1486, False, None)]),
       ("Removing the tree", [
          ("nfs4s3, --async all", 148, True, None),
          ("ZeroFS over NFS", 174, False, None),
          ("ZeroFS over 9P", 181, False, None),
          ("Amazon EFS", 623, False, None)])],
      longer=False)

chart("takeover.svg",
      "Replacing the server",
      "Seconds from the kill of the server.",
      [("Until the new server answers: metadata database of 1.3 GB, no client", [
          ("nfs4s3, started again", 32, True, "27–38"),
          ("nfs4s3, a standby takes over", 0.5, True, "0.5")]),
       ("Until a Linux client that reads and writes goes on: small database", [
          ("nfs4s3, started again", 3.1, True, "3.1"),
          ("nfs4s3, a standby takes over", 3.3, True, "3.3")])],
      longer=False)
