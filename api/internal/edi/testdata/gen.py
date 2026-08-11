"""Generate the sample 835 fixtures.

The ISA segment is fixed-width: a reader locates the element separator, the
component separator and the segment terminator by byte offset before it knows
how to tokenize anything else. Hand-editing it is how you get a file that every
parser rejects for a reason nobody can see, so it is built here instead.

Run from this directory:  python3 gen.py
"""


def isa(element="*", component=":", terminator="~", repeat="^"):
    """Build a spec-width ISA header: 105 characters plus the terminator."""
    parts = [
        "ISA",
        "00",
        " " * 10,
        "00",
        " " * 10,
        "ZZ",
        "PAYERSENDERID  ",   # 15
        "ZZ",
        "AGENCYRECEIVER ",   # 15
        "260301",
        "1200",
        repeat,
        "00501",
        "000000001",
        "0",
        "P",
    ]
    head = element.join(parts) + element + component
    assert len(head) == 105, f"ISA must be 105 chars before the terminator, got {len(head)}"
    return head + terminator


# CLP04 for each claim, in order. BPR02 must equal their sum.
CLAIM_PAYMENTS = [0.00, 505.00, 0.00, 202.55]
TOTAL_PAID = round(sum(CLAIM_PAYMENTS), 2)


def build(element="*", component=":", terminator="~", repeat="^", newline="\n"):
    e, t = element, terminator
    segs = [
        f"GS{e}HP{e}PAYERSENDERID{e}AGENCYRECEIVER{e}20260301{e}1200{e}1{e}X{e}005010X221A1",
        f"ST{e}835{e}0001",
        # Total paid by ACH on 2026-03-01, computed from the claims below.
        f"BPR{e}I{e}{TOTAL_PAID:.2f}{e}C{e}ACH{e}CCP{e}01{e}011000015{e}DA{e}1234567{e}1234567890{e}{e}01{e}021000021{e}DA{e}9876543{e}20260301",
        f"TRN{e}1{e}EFT20260301A{e}1411234567",
        f"REF{e}EV{e}NSHP01",
        f"DTM{e}405{e}20260301",
        # Payer.
        f"N1{e}PR{e}NORTH STAR HEALTH PLAN{e}XV{e}NSHP01",
        f"N3{e}100 MAIN ST",
        f"N4{e}MINNEAPOLIS{e}MN{e}55401",
        # Payee (the agency).
        f"N1{e}PE{e}LAKESIDE HOME CARE{e}XX{e}1467890123",
        f"N3{e}200 OAK AVE",
        f"N4{e}SAINT PAUL{e}MN{e}55101",
        f"REF{e}TJ{e}411234567",
        f"LX{e}1",

        # --- Claim 1: denied outright for missing visit verification data. ---
        f"CLP{e}AGY-10001{e}4{e}480.00{e}0.00{e}0.00{e}MC{e}NSHP2026060001{e}11{e}1",
        f"CAS{e}CO{e}16{e}480.00",
        f"NM1{e}QC{e}1{e}ALVAREZ{e}MARIA{e}{e}{e}{e}MI{e}MBR0001",
        f"NM1{e}82{e}1{e}OKAFOR{e}ADA{e}{e}{e}{e}XX{e}1598765432",
        f"MOA{e}{e}{e}N286",
        f"DTM{e}232{e}20260204",
        f"DTM{e}233{e}20260204",
        f"SVC{e}HC{component}T1019{component}U1{e}480.00{e}0.00{e}{e}32",
        f"DTM{e}472{e}20260204",
        f"CAS{e}CO{e}16{e}480.00",
        f"LQ{e}HE{e}N286",

        # --- Claim 2: paid, with a contractual write-off and a copay. ---
        f"CLP{e}AGY-10002{e}1{e}600.00{e}505.00{e}25.00{e}MC{e}NSHP2026060002{e}11{e}1",
        f"CAS{e}CO{e}45{e}70.00",
        f"CAS{e}PR{e}3{e}25.00",
        f"NM1{e}QC{e}1{e}VEGA{e}JORDAN{e}{e}{e}{e}MI{e}MBR0002",
        f"NM1{e}82{e}1{e}OKAFOR{e}ADA{e}{e}{e}{e}XX{e}1598765432",
        f"DTM{e}232{e}20260205",
        f"DTM{e}233{e}20260205",
        f"SVC{e}HC{component}T1019{e}600.00{e}505.00{e}{e}40",
        f"DTM{e}472{e}20260205",
        f"CAS{e}CO{e}45{e}70.00",
        f"CAS{e}PR{e}3{e}25.00",

        # --- Claim 3: denied for missing authorization, two service lines. ---
        f"CLP{e}AGY-10003{e}4{e}907.55{e}0.00{e}0.00{e}MC{e}NSHP2026060003{e}11{e}1",
        f"CAS{e}CO{e}197{e}907.55",
        f"NM1{e}QC{e}1{e}NGUYEN{e}TRAN{e}{e}{e}{e}MI{e}MBR0003",
        f"MOA{e}{e}{e}N130{e}M76",
        f"DTM{e}232{e}20260210",
        f"DTM{e}233{e}20260212",
        f"SVC{e}HC{component}T1019{component}U1{e}507.55{e}0.00{e}{e}34",
        f"DTM{e}472{e}20260210",
        f"CAS{e}CO{e}197{e}507.55",
        f"SVC{e}HC{component}S5125{e}400.00{e}0.00{e}{e}26",
        f"DTM{e}472{e}20260212",
        f"CAS{e}CO{e}197{e}400.00",

        # --- Claim 4: partially paid, several reasons on one CAS segment. ---
        f"CLP{e}AGY-10004{e}1{e}325.00{e}202.55{e}0.00{e}MC{e}NSHP2026060004{e}11{e}1",
        f"CAS{e}CO{e}45{e}52.45{e}{e}97{e}70.00",
        f"NM1{e}QC{e}1{e}OSEI{e}KWAME{e}{e}{e}{e}MI{e}MBR0004",
        f"DTM{e}232{e}20260218",
        f"DTM{e}233{e}20260218",

    ]

    # SE01 counts every segment from ST through SE inclusive. segs currently
    # holds GS plus the ST..(last claim segment) range, so the count is
    # everything after GS, plus the SE segment itself.
    st_index = next(i for i, seg in enumerate(segs) if seg.startswith(f"ST{e}"))
    se_count = len(segs) - st_index + 1
    segs.append(f"SE{e}{se_count}{e}0001")
    segs.append(f"GE{e}1{e}1")
    segs.append(f"IEA{e}1{e}000000001")

    return isa(element, component, terminator, repeat) + newline + newline.join(s + terminator for s in segs) + newline


if __name__ == "__main__":
    # Conventional delimiters, one segment per line.
    with open("sample.835", "w", newline="\n") as f:
        f.write(build())

    # Same content with non-standard delimiters and no line breaks at all --
    # both are legal and both appear in the wild. If the parser reads this one
    # identically, it is genuinely reading delimiters from the ISA rather than
    # assuming asterisks and tildes.
    with open("alt-delimiters.835", "w", newline="\n") as f:
        f.write(build(element="|", component=">", terminator="\\", repeat="^", newline=""))

    print("wrote sample.835 and alt-delimiters.835")
