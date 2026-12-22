"""Offline Office report builder. All inputs are data, never templates or executable formulas."""

import tempfile, functools, collections
from pathlib import Path
import io, json, os, re, zipfile, math, textwrap, unicodedata
from xml.sax.saxutils import escape
from numbers import Real

FONT = os.environ.get("WKOFFICE_FONT", "/usr/local/share/fonts/wqy-zenhei.ttc")
TYPES = {
    "docx": "docx",
    "xlsx": "xlsx",
    "pptx": "pptx",
    "pdf": "pdf",
    "word": "docx",
    "excel": "xlsx",
    "ppt": "pptx",
    "powerpoint": "pptx",
}
INK = "18344B"
MUTED = "496277"
PALE = "EFF5F7"
PAPER = "FFFFFF"
MINT = "D9EFEB"
LINE = "CBDCE1"
TEAL = "08685F"


def clean(x):
    return re.sub(
        r"[\x00-\x08\x0b\x0c\x0e-\x1f\ufffe\uffff]", "", str(x) if x is not None else ""
    )


@functools.lru_cache(maxsize=4096)
def width(x):
    return sum(2 if unicodedata.east_asian_width(ch) in "WFA" else 1 for ch in clean(x))


def chunks(txt, n):
    return [txt[i : i + n] for i in range(0, len(txt), n)] or [""]


def wrap(x, n):
    # Conservative width in half-em units, keeping numbers and words together where possible.
    out = []
    for line in clean(x).splitlines() or [""]:
        buf = ""
        used = 0
        for token in re.findall(r"[A-Za-z0-9_./%+-]+|.", line):
            pieces = [token] if width(token) <= n else list(token)
            for w in pieces:
                size = width(w)
                if used + size > n and buf:
                    if w in "，。；？！、：）》”]" and len(buf) > 1:
                        out.append(buf[:-1])
                        buf = buf[-1]
                        used = width(buf)
                    else:
                        out.append(buf)
                        buf = ""
                        used = 0
                buf += w
                used += size
        out.append(buf)
    return out


def fmt(v):
    return format(v, ".15g") if isinstance(v, float) else clean(v)


def textparts(s):
    for l in s.splitlines():
        t = l.strip()
        if not t:
            continue
        if t.startswith(("## ", "### ")):
            yield "h", t.lstrip("# ").strip()
        elif t.startswith(("- ", "* ", "• ")):
            yield "b", t[2:].strip()
        else:
            yield "p", t


def deliver(
    title,
    formats,
    sections=(),
    columns=(),
    rows=(),
    sum_columns=(),
    filename=None,
    chart=None,
):
    """sections=[(heading,body),...], rows is a list of lists. sum_columns uses exact column names."""
    title = clean(title).strip()
    if not title:
        raise ValueError("Provide a title")
    if isinstance(formats, str):
        formats = re.split(r"[,，+/\s、]+", formats)
    exts = list(dict.fromkeys(TYPES[f.lower().lstrip(".")] for f in formats if f))
    if not exts:
        raise ValueError("Choose docx, xlsx, pptx or pdf")
    sections = sections.items() if isinstance(sections, dict) else sections
    sections = [(clean(k), clean(v)) for k, v in sections]
    columns = [clean(c) for c in columns]
    rows = [list(r) for r in rows]
    if chart and any(k not in columns for k in chart):
        raise ValueError("chart must use existing column names")
    if any(isinstance(x, float) and not math.isfinite(x) for r in rows for x in r):
        raise ValueError("Found a non-finite number")
    if any(len(clean(x)) > 32767 for x in columns + [title]):
        raise ValueError("Header too long")
    if rows and (not columns or any(len(r) != len(columns) for r in rows)):
        raise ValueError("columns/rows length mismatch")
    if isinstance(sum_columns, str):
        sum_columns = [sum_columns]
    totals = {columns.index(k): 0 for k in sum_columns}
    supplied = None
    if totals and len(rows) > 1 and 0 not in totals:

        def labelled(r):
            return clean(r[0]).strip().rstrip("：:").lower() in {
                "合计",
                "汇总",
                "总计",
                "总人数",
                "合计人数",
                "总数",
                "total",
                "grand total",
            }

        if labelled(rows[-1]):
            supplied = rows.pop()
        if any(labelled(r) for r in rows):
            raise ValueError("Include detail rows only when using sum_columns")
    for j in totals:
        for r in rows:
            v = r[j]
            if v is not None and (not isinstance(v, Real) or not math.isfinite(v)):
                raise ValueError("Need numbers for " + columns[j])
        totals[j] = (
            sum(r[j] or 0 for r in rows)
            if all(isinstance(r[j], int) for r in rows)
            else math.fsum(r[j] or 0 for r in rows)
        )
        if supplied:
            check = supplied[j]
            if (
                check not in (None, "")
                and not clean(check).startswith("=")
                and not math.isclose(float(check), totals[j], abs_tol=1e-8)
            ):
                raise ValueError(
                    "Supplied total differs from detail rows: " + columns[j]
                )
    summary = [totals.get(c, "") for c in range(len(columns))]
    if totals and 0 not in totals:
        summary[0] = "合计"
    display = rows + ([summary] if totals else [])

    def colstats(labels, data):
        sizes = []
        for j, k in enumerate(labels):
            vals = [min(84, width(fmt(r[j]))) for r in data]
            sizes.append(max(6, width(k), max(vals, default=0)))
        return sizes

    sizes = colstats(columns, display)
    wide = len(columns) > 6 or sum(sizes) > 109

    def groups(maxcols):
        if len(columns) <= maxcols:
            return [list(range(len(columns)))]
        return [[0] + g for g in chunks(list(range(1, len(columns))), maxcols - 1)]

    def alloc(idx, total, minsize, cap):
        weights = [min(sizes[j], cap) for j in idx]
        return [
            minsize + (total - minsize * len(idx)) * v / sum(weights) for v in weights
        ]

    def short(s, n):
        return s if width(s) <= n else wrap(s, n - 2)[0] + "…"

    if chart:
        if len(chart) != 2 or chart[0] == chart[1] or not rows:
            raise ValueError("Provide chart=(category, additive measure) with rows")
        cat, measure = map(columns.index, chart)
        amounts = collections.defaultdict(list)
        for row in rows:
            label = fmt(row[cat])
            if not label.strip() or not isinstance(row[measure], Real):
                raise ValueError("Chart needs labels and numbers")
            amounts[label].append(row[measure])
        if any(label.startswith(("=", "{=")) for label in amounts) or clean(
            chart[1]
        ).startswith(("=", "{=")):
            raise ValueError("Chart labels must not be formulas")
        chartdata = [(k, math.fsum(v)) for k, v in amounts.items()]
        if not 1 <= len(chartdata) <= 15 or max(width(k) for k in amounts) > 34:
            raise ValueError("Chart supports 1–15 groups with short labels")
        vals = [v for k, v in chartdata]
        axismin = min(0, min(vals) * 1.24)
        axismax = max(0, max(vals) * 1.24) if any(vals) else 1
        charttitle = chart[0] + " · " + chart[1] + "合计"
    out = Path(os.environ.get("WKOFFICE_OUTPUT", "/workspace/output"))
    out.mkdir(exist_ok=True, parents=True)
    stem = re.sub(r'[\\/:*?"<>|]', "-", clean(filename or title)).strip(". \n")
    stem = re.sub(r"\.(docx|xlsx|pptx|pdf)$", "", stem, flags=re.I)[:65] or "报告"

    def word(path):
        from docx import Document
        from docx.enum.section import WD_ORIENT
        from docx.shared import Pt, Cm, RGBColor
        from docx.oxml.ns import qn, nsdecls
        from docx.oxml import OxmlElement, parse_xml

        d = Document()
        d.core_properties.title = title[:250]
        d.core_properties.author = "WeKnora"
        for name, size, color, bold in [
            ("Normal", 11.5, INK, False),
            ("Title", 23, INK, True),
            ("Heading 1", 16, TEAL, True),
            ("Heading 2", 13, INK, True),
            ("List Bullet", 11.5, INK, False),
            ("Header", 9, MUTED, False),
            ("Footer", 9, MUTED, False),
        ]:
            st = d.styles[name]
            st.font.name = "Calibri"
            st.font.size = Pt(size)
            st.font.color.rgb = RGBColor.from_string(color)
            st.font.bold = bold
            ff = st.element.get_or_add_rPr().rFonts
            for k in list(ff.attrib):
                if "theme" in k.lower():
                    ff.attrib.pop(k)
            ff.set(qn("w:eastAsia"), "微软雅黑" if bold else "宋体")
            pf = st.paragraph_format
            pf.space_before = Pt(11 if name.startswith("Heading") else 0)
            pf.space_after = Pt(8 if name == "Title" else 5)
            pf.line_spacing = 1.36 if name in ("Normal", "List Bullet") else 1.18
            pf.widow_control = True
            if bold:
                pf.keep_with_next = True
        for border in d.styles["Title"].element.xpath("./w:pPr/w:pBdr"):
            border.getparent().remove(border)
        sec = d.sections[0]

        def paper(sec, land):
            sec.orientation = WD_ORIENT.LANDSCAPE if land else WD_ORIENT.PORTRAIT
            sec.page_width = Cm(29.7 if land else 21)
            sec.page_height = Cm(21 if land else 29.7)
            sec.left_margin = sec.right_margin = Cm(1.8 if land else 2.2)
            sec.top_margin = sec.bottom_margin = Cm(1.95 if land else 2.15)
            sec.header_distance = sec.footer_distance = Cm(0.94)

        paper(sec, wide and not sections)
        if (
            len(sections) > 3
            or len(rows) > 18
            or sum(width(v) for h, v in sections) > 1200
        ):
            h = sec.header.paragraphs[0]
            h.text = short(title, 74)
            h._p.get_or_add_pPr().append(
                parse_xml(
                    f'<w:pBdr {nsdecls("w")}><w:bottom w:val="single" w:sz="6" w:space="4" w:color="{LINE}"/></w:pBdr>'
                )
            )
            p = sec.footer.paragraphs[0]
            p.alignment = 2
            for prefix, field in [("第 ", "PAGE"), (" 页    /    共 ", "NUMPAGES")]:
                p.add_run(prefix)
                p._p.append(
                    parse_xml(f'<w:fldSimple {nsdecls("w")} w:instr="{field}"/>')
                )
            p.add_run(" 页")
        t = d.add_heading(title, 0)
        t.paragraph_format.keep_with_next = bool(sections or columns)
        for heading, body in sections:
            if heading:
                d.add_heading(heading, 1)
            for kind, line in textparts(body):
                if kind == "h":
                    d.add_heading(line, 2)
                else:
                    d.add_paragraph(
                        line, style="List Bullet" if kind == "b" else "Normal"
                    )
        if columns:
            if wide and sections:
                paper(d.add_section(), True)
            idxs = groups(10)
            for gi, idx in enumerate(idxs):
                if gi:
                    d.add_page_break()
                if len(idxs) > 1 or (sections and len(rows) > 15):
                    d.add_heading(
                        "数据明细"
                        + (f"  {gi + 1} / {len(idxs)}" if len(idxs) > 1 else ""),
                        1,
                    )
                table = d.add_table(rows=0, cols=len(idx))
                table.autofit = False
                widths = [
                    round(v) for v in alloc(idx, 14760 if wide else 9390, 670, 34)
                ]
                for c, w in zip(table.columns, widths):
                    c.width = Pt(w / 20)
                padding = "".join(
                    f'<w:{k} w:w="{v}" w:type="dxa"/>'
                    for k, v in [
                        ("left", 75),
                        ("right", 75),
                        ("top", 66),
                        ("bottom", 66),
                    ]
                )
                table._tbl.tblPr.append(
                    parse_xml(f"<w:tblCellMar {nsdecls('w')}>{padding}</w:tblCellMar>")
                )
                for i, row in enumerate([columns] + display):
                    bottom = bool(totals and i == len(display))
                    bold = not i or bottom
                    fill = (
                        INK if not i else MINT if bottom else PALE if i % 2 else PAPER
                    )
                    col = PAPER if not i else TEAL if bottom else INK
                    size = 19 if len(idx) > 6 else 21
                    flags = ("<w:tblHeader/>" if not i else "") + (
                        "<w:cantSplit/>"
                        if all(width(fmt(row[j])) < 360 for j in idx)
                        else ""
                    )
                    cells = []
                    for j, w in zip(idx, widths):
                        val = fmt(row[j])
                        align = "right" if isinstance(row[j], Real) else "left"
                        text = '</w:t><w:br/><w:t xml:space="preserve">'.join(
                            escape(s) for s in val.split("\n")
                        )
                        cells.append(
                            f'<w:tc><w:tcPr><w:tcW w:w="{w}" w:type="dxa"/><w:shd w:fill="{fill}"/><w:vAlign w:val="center"/></w:tcPr>'
                            f'<w:p><w:pPr><w:widowControl w:val="0"/><w:spacing w:before="0" w:after="0" w:line="268" w:lineRule="auto"/><w:jc w:val="{align}"/></w:pPr>'
                            f'<w:r><w:rPr><w:rFonts w:ascii="Calibri" w:hAnsi="Calibri" w:eastAsia="微软雅黑"/><w:b w:val="{int(bold)}"/><w:color w:val="{col}"/><w:sz w:val="{size}"/></w:rPr>'
                            f'<w:t xml:space="preserve">{text}</w:t></w:r></w:p></w:tc>'
                        )
                    table._tbl.append(
                        parse_xml(
                            f"<w:tr {nsdecls('w')}><w:trPr>{flags}</w:trPr>{''.join(cells)}</w:tr>"
                        )
                    )
        d.save(path)
        with zipfile.ZipFile(path) as z:
            from lxml import etree

            with z.open("word/document.xml") as src:
                count = 0
                for _, el in etree.iterparse(src, tag=qn("w:tr")):
                    count += 1
                    el.clear()
                assert (
                    count == (1 + len(display)) * len(groups(10))
                    if columns
                    else count == 0
                )

    def excel(path):
        import xlsxwriter
        from xlsxwriter.utility import xl_col_to_name as letter
        from lxml import etree

        book = xlsxwriter.Workbook(
            str(path),
            {
                "constant_memory": True,
                "strings_to_formulas": False,
                "strings_to_urls": False,
            },
        )
        book.set_properties({"title": title, "author": "WeKnora"})

        def style(**kw):
            return book.add_format(
                dict(
                    {
                        "font_name": "Microsoft YaHei",
                        "font_size": 10,
                        "font_color": INK,
                        "valign": "vcenter",
                        "indent": 1,
                    },
                    **kw,
                )
            )

        cap = style(
            bold=True, font_size=15, font_color=PAPER, bg_color=INK, text_wrap=True
        )
        head = style(bold=True, font_color=TEAL, bg_color=MINT, text_wrap=True)

        @functools.lru_cache(None)
        def cellfmt(parity, kind):
            return style(
                **dict(
                    {"bg_color": [PAPER, PALE, MINT][parity]},
                    **(
                        {"bold": True, "top": 1, "top_color": TEAL}
                        if parity == 2
                        else {}
                    ),
                ),
                **(
                    {"text_wrap": True}
                    if kind == "s"
                    else {
                        "align": "right",
                        "num_format": "#,##0" if kind == "i" else "#,##0.00##########",
                    }
                ),
            )

        def setup(sh, labels, ws):
            sh.set_tab_color(TEAL)
            sh.hide_gridlines(2)
            sh.set_zoom(90)
            sh.freeze_panes(2, 1 if len(labels) > 3 else 0)
            sh.set_paper(9)
            sh.fit_to_pages(1, 0)
            sh.repeat_rows(0, 1)
            sh.set_margins(0.33, 0.33, 0.55, 0.55)
            if sum(ws) > 110:
                sh.set_landscape()
            sh.set_footer("&L&A&R&P / &N", {"margin": 0.2})
            for j, size in enumerate(ws):
                sh.set_column(j, j, size)
            sh.set_row(
                0,
                min(
                    400,
                    12
                    + 24
                    * max(1, math.ceil(1.65 * width(title) / max(22, sum(ws) - 5))),
                ),
            )
            sh.merge_range(0, 0, 0, max(1, len(labels) - 1), title, cap)
            sh.set_row(
                1,
                max(
                    28,
                    6
                    + 16
                    * max(
                        math.ceil(width(l) / max(6, z - 6)) for l, z in zip(labels, ws)
                    ),
                ),
            )
            sh.write_row(1, 0, labels, head)

        def table(sh, labels, records, data):
            if len(records) > 1048573 or len(labels) > 16384:
                raise ValueError("Excel worksheet limit exceeded, split the data")
            ws = [min(52, max(13, v + 6)) for v in sizes] if data else [31, 90]
            if data:
                for j in totals:
                    ws[j] = min(60, max(ws[j], len(format(totals[j], ",.2f")) + 6))
            if len(ws) == 1:
                ws[0] = max(ws[0], 36)
            setup(sh, labels, ws)
            numtypes = [
                "i"
                if all(
                    not isinstance(r[j], float) or r[j].is_integer() for r in records
                )
                else "f"
                for j in range(len(labels))
            ]
            for i, r in enumerate(records, 2):
                lines = 1
                for j, x in enumerate(r):
                    if isinstance(x, Real):
                        sh.write_number(i, j, x, cellfmt(i % 2, numtypes[j]))
                    else:
                        txt = clean(x)
                        if len(txt) > 32767:
                            raise ValueError("Excel cell too long, split the text")
                        sh.write_string(i, j, txt, cellfmt(i % 2, "s"))
                        lines = max(
                            lines,
                            sum(
                                max(1, math.ceil(1.06 * width(line) / (ws[j] - 4)))
                                for line in txt.splitlines()
                            ),
                        )
                sh.set_row(i, min(400, 7 + 17 * lines))
            if data and records:
                sh.autofilter(1, 0, len(records) + 1, len(labels) - 1)
                if totals:
                    i = len(records) + 2
                    sh.set_row(i, 27)
                    for j, x in enumerate(summary):
                        if j in totals:
                            L = letter(j)
                            sh.write_formula(
                                i, j, f"=SUM({L}3:{L}{i})", cellfmt(2, numtypes[j]), x
                            )
                        else:
                            sh.write_string(i, j, fmt(x), cellfmt(2, "s"))

        if columns:
            table(book.add_worksheet("数据"), columns, rows, True)
        if chart:
            sh = book.add_worksheet("汇总")
            setup(sh, [chart[0], chart[1] + "合计"], [32, 28])
            sh.set_landscape()
            sh.fit_to_pages(1, 1)
            n = len(rows) + 2
            a, b = letter(cat), letter(measure)
            for i, (key, num) in enumerate(chartdata, 2):
                sh.write_string(i, 0, key, cellfmt(i % 2, "s"))
                # Literal criteria, including *, ? and operators in text labels.
                criterion = f'"="&SUBSTITUTE(SUBSTITUTE(SUBSTITUTE(A{i + 1},"~","~~"),"*","~*"),"?","~?")'
                sh.write_formula(
                    i,
                    1,
                    f"=SUMIF('数据'!${a}$3:${a}${n},{criterion},'数据'!${b}$3:${b}${n})",
                    cellfmt(i % 2, "i" if num.is_integer() else "f"),
                    num,
                )
                sh.set_row(i, 30)
            ch = book.add_chart({"type": "bar"})
            ch.add_series(
                {
                    "name": ["汇总", 1, 1],
                    "categories": ["汇总", 2, 0, len(chartdata) + 1, 0],
                    "values": ["汇总", 2, 1, len(chartdata) + 1, 1],
                    "categories_data": [x[0] for x in chartdata],
                    "values_data": [x[1] for x in chartdata],
                    "fill": {"color": TEAL},
                    "border": {"none": True},
                    "data_labels": {"value": True},
                }
            )
            ch.set_x_axis({"min": axismin, "max": axismax})
            ch.set_title({"name": charttitle})
            ch.set_legend({"none": True})
            ch.set_size({"width": 620, "height": max(330, 38 * len(chartdata) + 90)})
            sh.insert_chart("D2", ch)
        if sections or not columns:
            notes = []
            for h, v in sections or [("标题", title)]:
                parts = wrap(v, 74)
                for i, block in enumerate(chunks(parts, 13)):
                    notes.append((h + ("（续）" if i else ""), "\n".join(block)))
            table(book.add_worksheet("说明"), ["主题", "内容"], notes, False)
        book.close()
        # Validate every computed total in one forward read, without rebuilding the workbook.
        with zipfile.ZipFile(path) as z, z.open("xl/worksheets/sheet1.xml") as src:
            hits = {}
            cnt = 0
            for _, el in etree.iterparse(src, tag="{*}row"):
                cnt += 1
                if cnt == 1:
                    assert el.findtext(".//{*}t") == title
                for f in el.findall("./{*}c/{*}f"):
                    c = f.getparent()
                    hits[c.get("r")] = (f.text, float(c.findtext("{*}v")))
                el.clear()
            if columns:
                assert cnt == 2 + len(rows) + int(bool(totals and rows))
                if rows:
                    for j, v in totals.items():
                        L = letter(j)
                        n = len(rows) + 2
                        formula, cache = hits[f"{L}{n + 1}"]
                        assert formula == f"SUM({L}3:{L}{n})" and math.isclose(
                            cache, v, abs_tol=1e-8
                        )

    def deck(path):
        from pptx import Presentation
        from pptx.util import Inches, Pt
        from pptx.dml.color import RGBColor
        from pptx.oxml.xmlchemy import OxmlElement
        from pptx.enum.text import MSO_AUTO_SIZE, MSO_ANCHOR, PP_ALIGN
        from pptx.enum.shapes import MSO_SHAPE

        doc = Presentation()
        doc.slide_width = Inches(13.33333)
        doc.slide_height = Inches(7.5)
        doc.core_properties.title = title[:250]
        doc.core_properties.author = "WeKnora"
        rgb = RGBColor.from_string

        def slide(color=PAPER):
            s = doc.slides.add_slide(doc.slide_layouts[6])
            s.background.fill.solid()
            s.background.fill.fore_color.rgb = rgb(color)
            return s

        def rect(s, x, y, w, h, c):
            r = s.shapes.add_shape(
                MSO_SHAPE.RECTANGLE, *[Inches(z) for z in (x, y, w, h)]
            )
            r.fill.solid()
            r.fill.fore_color.rgb = rgb(c)
            r.line.fill.background()
            r.shadow.inherit = False

        def style(p, size, color, bold=False, align=PP_ALIGN.LEFT):
            p.font.name = "Microsoft YaHei"
            p.font.size = Pt(size)
            p.font.color.rgb = rgb(color)
            p.font.bold = bold
            p.alignment = align
            p.space_before = Pt(0)
            p.space_after = Pt(0)
            p.line_spacing = Pt(size * 1.34)
            f = OxmlElement("a:ea")
            f.set("typeface", "Microsoft YaHei")
            p._p.get_or_add_pPr().get_or_add_defRPr().append(f)

        def text(s, x, y, w, h, txt, sz, color=INK, bold=False, align=PP_ALIGN.LEFT):
            f = s.shapes.add_textbox(*[Inches(z) for z in (x, y, w, h)]).text_frame
            f.word_wrap = False
            f.auto_size = MSO_AUTO_SIZE.NONE
            f.vertical_anchor = MSO_ANCHOR.MIDDLE
            f.margin_top = f.margin_bottom = f.margin_left = f.margin_right = 0
            f.text = clean(txt)
            for p in f.paragraphs:
                style(p, sz, color, bold, align)

        def heading(s, txt, cont=""):
            for size in [28, 24, 21, 18, 16]:
                lines = wrap(txt, int(11.95 * 72 / (size * 0.63)))
                if len(lines) * size * 1.34 < 72:
                    break
            else:
                raise ValueError(
                    "Split long slide headings into a short title and body"
                )
            text(s, 0.67, 0.30, 11.98, 1.02, "\n".join(lines), size, INK, True)
            rect(s, 0.7, 1.42, 11.92, 0.018, LINE)
            text(s, 0.7, 6.91, 10.42, 0.32, short(cont or title, 86), 11, MUTED)

        s = slide(INK)
        for size in [39, 34, 30, 26, 22, 18]:
            lines = wrap(title, int(11.6 * 72 / (size * 0.63)))
            if len(lines) * size * 1.34 < 324:
                break
        else:
            raise ValueError("Please shorten presentation title")
        y = 3.7 - len(lines) * size * 0.67 / 72
        rect(s, 0.86, y - 0.39, 1.14, 0.068, "52C2AC")
        text(
            s,
            0.84,
            y,
            11.65,
            len(lines) * size * 1.35 / 72,
            "\n".join(lines),
            size,
            PAPER,
            True,
        )
        if chart:
            from pptx.chart.data import CategoryChartData
            from pptx.enum.chart import XL_CHART_TYPE, XL_LABEL_POSITION

            for group in chunks(chartdata, 8):
                s = slide()
                heading(s, charttitle)
                data = CategoryChartData()
                data.categories = [x[0] for x in group]
                data.add_series(chart[1], [x[1] for x in group])
                c = s.shapes.add_chart(
                    XL_CHART_TYPE.BAR_CLUSTERED,
                    Inches(0.7),
                    Inches(1.7),
                    Inches(11.82),
                    Inches(4.94),
                    data,
                ).chart
                c.has_legend = False
                c.has_title = False
                c.font.name = "Microsoft YaHei"
                c.font.size = Pt(14)
                c.value_axis.has_major_gridlines = False
                c.value_axis.minimum_scale = axismin
                c.value_axis.maximum_scale = axismax
                c.series[0].format.fill.solid()
                c.series[0].format.fill.fore_color.rgb = rgb(TEAL)
                c.plots[0].has_data_labels = True
                labels = c.plots[0].data_labels
                labels.position = XL_LABEL_POSITION.OUTSIDE_END
                labels.font.size = Pt(13)
                labels.font.color.rgb = rgb(INK)

        def prose(v, n):
            # Prefer ending lines at phrase boundaries, keeping a short tail together.
            parts = []
            for token in re.split("(?<=[。！？；，、])", v):
                if not token:
                    continue
                if parts and width(parts[-1]) + width(token) <= n:
                    parts[-1] += token
                else:
                    parts.extend(wrap(token, n))
            if len(parts) > 1 and width(parts[-1]) <= 10:
                last = parts[-2] + parts[-1]
                if width(last) <= n:
                    parts[-2:] = [last]
                elif not re.search("[。！？；，、]$", parts[-2]):
                    pair = wrap(last, max((width(last) + 3) // 2, 12))
                    if len(pair) == 2:
                        parts[-2:] = pair
            return parts

        for h, body in sections:
            lines = []
            for kind, v in textparts(body):
                ls = prose(v, 63 if kind == "b" else 66)
                for i, line in enumerate(ls):
                    lines.append((kind, i, line))
            pages = []
            block = []
            used = 0
            for kind, i, line in lines:
                height = 0.414 + (0.124 if i == 0 and block else 0)
                if used + height > (4.45 if kind == "h" else 4.95):
                    pages.append(block)
                    block = []
                    used = 0
                    height = 0.414
                block.append((kind, i, line, used + height - 0.414))
                used += height
            if block or not pages:
                pages.append(block)
            if len(pages) > 1 and len(pages[-1]) < 4:
                tail = pages[-1]
                cut = max(1, len(pages[-2]) - (5 - len(tail)))
                while cut > 1 and (
                    pages[-2][cut - 1][0] == "h"
                    or (width(pages[-2][cut - 1][2]) <= 26 and pages[-2][cut][0] == "b")
                ):
                    cut -= 1
                while (
                    cut > 1
                    and cut < len(pages[-2])
                    and width(pages[-2][cut][2]) <= 12
                    and pages[-2][cut][1] > 0
                ):
                    cut -= 1
                shifted = pages[-2][cut:] + tail
                if (
                    sum(0.414 + (0.124 if i == 0 else 0) for k, i, t, v in shifted)
                    < 4.95
                ):
                    pages[-2] = pages[-2][:cut]
                    pages[-1] = []
                    used = 0
                    for k, i, t, off in shifted:
                        if not i and used:
                            used += 0.124
                        pages[-1].append((k, i, t, used))
                        used += 0.414
            for pi, page in enumerate(pages):
                s = slide()
                heading(s, (h or title) + ("（续）" if pi else ""))
                for kind, i, line, offset in page:
                    y = 1.74 + offset * min(1.4, 4.48 / max(1, page[-1][-1]))
                    if kind == "b" and not i:
                        rect(s, 0.79, y + 0.166, 0.081, 0.081, TEAL)
                    text(
                        s,
                        1.05 if kind == "b" else 0.72,
                        y,
                        11.44 if kind == "b" else 11.86,
                        0.414,
                        line,
                        20,
                        TEAL if kind == "h" else INK,
                        kind == "h",
                    )
        if columns:
            panels = groups(6)
            for gi, idx in enumerate(panels):
                ws = alloc(idx, 11.92, 1.05, 24)
                sz = 14 if len(idx) > 4 else 16
                caps = [max(4, int((w * 72 - 15) / (0.635 * sz))) for w in ws]

                def layout(r):
                    return [wrap(fmt(r[j]), c) for j, c in zip(idx, caps)]

                head = layout(columns)

                def height(n):
                    return max(0.54, (n * sz * 1.36 + 13) / 72)

                top = height(max(map(len, head)))
                if top > 2.1:
                    raise ValueError("Shorten long table headings or use fewer columns")
                maxlines = int(((4.96 - top) * 72 - 13) / (sz * 1.36))
                pages = []
                part = []
                used = top
                for ri, r in enumerate(display, 1):
                    laid = layout(r)
                    n = max(map(len, laid))
                    for start in range(0, n, maxlines):
                        block = [ls[start : start + maxlines] for ls in laid]
                        if start and len(laid[0]) <= maxlines:
                            block[0] = laid[0]
                        rh = height(max(map(len, block)))
                        if used + rh > 4.98 or (
                            ri == len(rows)
                            and totals
                            and used + rh + 0.56 > 4.98
                            and part
                        ):
                            if part:
                                pages.append(part)
                            part = []
                            used = top
                        part.append((ri, r, block, rh))
                        used += rh
                if part or not pages:
                    pages.append(part)
                for pi, part in enumerate(pages):
                    s = slide()
                    suffix = f"    {gi + 1} / {len(panels)}" if len(panels) > 1 else ""
                    if len(pages) > 1 and part:
                        a = part[0][0]
                        b = min(len(rows), part[-1][0])
                        suffix += f"    第 {a}–{b} 条" if a <= b else "    合计"
                    heading(s, "数据明细" + suffix)
                    data = [(0, columns, head, top)] + part
                    t = s.shapes.add_table(
                        len(data),
                        len(idx),
                        Inches(0.7),
                        Inches(1.72),
                        Inches(11.92),
                        Inches(sum(r[3] for r in data)),
                    ).table
                    t.first_row = False
                    t.horz_banding = False
                    for j, w in enumerate(ws):
                        t.columns[j].width = Inches(w)
                    for i, (ri, r, ls, rh) in enumerate(data):
                        t.rows[i].height = Inches(rh)
                        last = bool(totals and ri == len(display))
                        fill = (
                            INK
                            if not i
                            else MINT
                            if last
                            else PALE
                            if i % 2
                            else "F9FBFC"
                        )
                        for j, col in enumerate(idx):
                            c = t.cell(i, j)
                            c.fill.solid()
                            c.fill.fore_color.rgb = rgb(fill)
                            c.margin_left = c.margin_right = Pt(6)
                            c.margin_top = c.margin_bottom = Pt(2)
                            c.vertical_anchor = MSO_ANCHOR.MIDDLE
                            c.text = "\n".join(ls[j])
                            c.text_frame.word_wrap = False
                            c.text_frame.auto_size = MSO_AUTO_SIZE.NONE
                            for p in c.text_frame.paragraphs:
                                style(
                                    p,
                                    sz,
                                    PAPER if not i else TEAL if last else INK,
                                    not i or last,
                                    PP_ALIGN.RIGHT
                                    if isinstance(r[col], Real)
                                    else PP_ALIGN.LEFT,
                                )
        for i, s in enumerate(doc.slides, 1):
            if i > 1:
                text(
                    s,
                    11.24,
                    6.91,
                    1.37,
                    0.32,
                    f"{i:02d} / {len(doc.slides):02d}",
                    11,
                    TEAL,
                    True,
                    PP_ALIGN.RIGHT,
                )
        doc.save(path)
        assert len(Presentation(path).slides) == len(doc.slides)

    def pdf(path):
        from reportlab.platypus import (
            BaseDocTemplate,
            LongTable,
            TableStyle,
            Paragraph,
            Spacer,
            PageTemplate,
            Frame,
            PageBreak,
            NextPageTemplate,
            CondPageBreak,
        )
        from reportlab.lib.styles import ParagraphStyle
        from reportlab.lib.pagesizes import A4, landscape
        from reportlab.pdfbase import pdfmetrics
        from reportlab.pdfbase.ttfonts import TTFont
        from reportlab.lib import colors
        from pypdf import PdfReader

        pdfmetrics.registerFont(TTFont("WQY", FONT))
        hexcolor = lambda x: colors.HexColor("#" + x)

        class Report(BaseDocTemplate):
            def afterFlowable(self, f):
                label = getattr(f, "bookmark", None)
                if label:
                    key = "sec" + str(self.seq.nextf("sectionID"))
                    self.canv.bookmarkHorizontalAbsolute(key, self.frame._y + f.height)
                    self.canv.addOutlineEntry(label, key, 0, False)

        def page(c, doc):
            w, h = c._pagesize
            c.saveState()
            c.setFont("WQY", 8.5)
            c.setFillColor(hexcolor(MUTED))
            if doc.page > 1:
                c.drawString(44, h - 30, short(title, 82))
                c.setStrokeColor(hexcolor(LINE))
                c.setLineWidth(0.55)
                c.line(44, h - 38, w - 44, h - 38)
            c.drawRightString(w - 44, 24, f"第  {doc.page}  页")
            c.restoreState()

        def template(name, dim):
            w, h = dim
            return PageTemplate(
                id=name,
                pagesize=dim,
                frames=[
                    Frame(
                        44,
                        48,
                        w - 88,
                        h - 101,
                        leftPadding=0,
                        rightPadding=0,
                        topPadding=0,
                        bottomPadding=0,
                    )
                ],
                onPage=page,
            )

        mixed = wide and sections
        size = landscape(A4) if wide and not sections else A4
        doc = Report(
            str(path), pagesize=size, title=title, author="WeKnora", pageCompression=1
        )
        doc.addPageTemplates(
            [template("normal", size), template("wide", landscape(A4))]
        )

        @functools.lru_cache(None)
        def style(sz, color, kind):
            return ParagraphStyle(
                "cn",
                fontName="WQY",
                fontSize=sz,
                textColor=hexcolor(color),
                leading=sz * (1.32 if kind == "cell" else 1.61),
                wordWrap="CJK",
                spaceBefore=9 if kind == "h" else 0,
                spaceAfter=0 if kind == "cell" else 6,
                leftIndent=16 if kind == "b" else 0,
                firstLineIndent=-12 if kind == "b" else 0,
                allowWidows=False,
                allowOrphans=False,
                keepWithNext=kind == "h",
            )

        def p(t, sz=11, color=INK, kind="p", bookmark=False):
            a = Paragraph(
                ("•  " if kind == "b" else "")
                + escape(clean(t)).replace("\n", "<br/>"),
                style(sz, color, kind),
            )
            if bookmark:
                a.bookmark = clean(t)
            return a

        story = [p(title, 21), Spacer(1, 4)]
        for h, v in sections:
            if h:
                story.append(p(h, 15, TEAL, "h", True))
            for kind, line in textparts(v):
                if kind == "p" and width(line) > 610:
                    piece = ""
                    for sentence in re.split("(?<=[。！？])", line):
                        if piece and width(piece + sentence) > 555:
                            story.append(p(piece))
                            piece = ""
                        piece += sentence
                    if piece:
                        story.append(p(piece))
                else:
                    story.append(
                        p(
                            line,
                            12 if kind == "h" else 11,
                            TEAL if kind == "h" else INK,
                            kind,
                        )
                    )
        if columns:
            if mixed:
                story.extend([NextPageTemplate("wide"), PageBreak()])
            idxs = groups(10)
            for gi, idx in enumerate(idxs):
                if gi:
                    story.append(PageBreak())
                if len(idxs) > 1 or (sections and len(rows) > 15):
                    story.extend(
                        [
                            CondPageBreak(115),
                            p(
                                "数据明细"
                                + (
                                    f"  {gi + 1} / {len(idxs)}" if len(idxs) > 1 else ""
                                ),
                                15,
                                TEAL,
                                "h",
                                True,
                            ),
                        ]
                    )
                ws = alloc(idx, (landscape(A4) if wide else A4)[0] - 88, 34, 34)
                fs = 9 if len(idx) > 6 else 10
                data = []
                huge = False
                for i, row in enumerate([columns] + display):
                    line = []
                    for k, j in enumerate(idx):
                        v = fmt(row[j])
                        huge = huge or len(v) > 160
                        if (
                            "\n" not in v
                            and pdfmetrics.stringWidth(v, "WQY", fs) < ws[k] - 11
                        ):
                            line.append(v)
                        else:
                            line.append(p(v, fs, INK if i else PAPER, "cell"))
                    data.append(line)
                tab = LongTable(
                    data,
                    colWidths=ws,
                    repeatRows=1,
                    splitInRow=int(huge),
                    hAlign="LEFT",
                )
                rules = [
                    ("FONT", (0, 0), (-1, -1), "WQY", fs, fs * 1.32),
                    ("BACKGROUND", (0, 0), (-1, 0), hexcolor(INK)),
                    ("TEXTCOLOR", (0, 0), (-1, 0), colors.white),
                    ("TEXTCOLOR", (0, 1), (-1, -1), hexcolor(INK)),
                    (
                        "ROWBACKGROUNDS",
                        (0, 1),
                        (-1, -1),
                        [hexcolor(PALE), colors.white],
                    ),
                    ("VALIGN", (0, 0), (-1, -1), "MIDDLE"),
                    ("TOPPADDING", (0, 0), (-1, -1), 5),
                    ("BOTTOMPADDING", (0, 0), (-1, -1), 5),
                    ("LEFTPADDING", (0, 0), (-1, -1), 5),
                    ("RIGHTPADDING", (0, 0), (-1, -1), 5),
                ]
                for k, j in enumerate(idx):
                    if rows and all(
                        isinstance(r[j], Real) or r[j] is None for r in rows
                    ):
                        rules.append(("ALIGN", (k, 1), (k, -1), "RIGHT"))
                if totals:
                    rules.extend(
                        [
                            ("BACKGROUND", (0, -1), (-1, -1), hexcolor(MINT)),
                            ("LINEABOVE", (0, -1), (-1, -1), 0.6, hexcolor(TEAL)),
                        ]
                    )
                tab.setStyle(TableStyle(rules))
                story.extend([Spacer(1, 6), tab])
        doc.build(story)
        reader = PdfReader(str(path))
        assert (
            reader.pages[0].extract_text().strip()
            and reader.pages[-1].extract_text().strip()
        )

    files = []
    with tempfile.TemporaryDirectory(prefix="wkoffice-") as stage:
        for ext in exts:
            path = Path(stage) / (stem + "." + ext)
            {"docx": word, "xlsx": excel, "pptx": deck, "pdf": pdf}[ext](path)
            if ext != "pdf":
                with zipfile.ZipFile(path) as z:
                    assert z.testzip() is None
            files.append(path)
        for f in files:
            if (out / f.name).is_symlink() or (out / f.name).is_dir():
                raise ValueError("Invalid output path")
        for f in files:
            import shutil

            # Both tmp and output normally reside on the same sandbox overlay.
            path = out / f.name
            if f.stat().st_dev == out.stat().st_dev:
                os.replace(f, path)
            else:
                fd, tmp = tempfile.mkstemp(dir=out, prefix=".wk-")
                try:
                    with os.fdopen(fd, "wb") as to, f.open("rb") as fr:
                        shutil.copyfileobj(fr, to)
                    os.replace(tmp, path)
                finally:
                    Path(tmp).unlink(missing_ok=True)
            print(path, path.stat().st_size, "bytes OK", flush=True)
    receipt = {
        "formats": exts,
        "sections": len(sections),
        "detail_rows": len(rows),
        "column_count": len(columns),
    }
    if totals:
        receipt["totals"] = [
            {"column": columns[j][:60], "value": fmt(v)}
            for j, v in list(totals.items())[:24]
        ]
    if chart and any(x in exts for x in ("pptx", "xlsx")):
        receipt["chart_groups"] = len(chartdata)
    if "xlsx" in exts:
        receipt["xlsx_verified_SUM"] = len(totals) if rows else 0
    print(
        "WKOFFICE_OK " + json.dumps(receipt, ensure_ascii=False, separators=(",", ":")),
        flush=True,
    )
    return [str(out / f.name) for f in files]
