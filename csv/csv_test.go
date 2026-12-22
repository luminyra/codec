package csv_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/luminyra/codec"
	"github.com/luminyra/codec/csv"
	"github.com/luminyra/errs"
)

type order struct {
	ID    int64  `csv:"order_id"`
	Item  string `csv:"sku"`
	Units int32  `csv:"units"`
}

// cents is a value-receiver TextMarshaler and pointer-receiver TextUnmarshaler
// representing signed currency amounts like "-12.34".
type cents int64

func (c cents) MarshalText() ([]byte, error) {
	sign := ""
	v := int64(c)
	if v < 0 {
		sign = "-"
		v = -v
	}
	return fmt.Appendf(nil, "%s%d.%02d", sign, v/100, v%100), nil
}

func (c *cents) UnmarshalText(b []byte) error {
	s := string(b)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	whole, frac, ok := strings.Cut(s, ".")
	if !ok || len(frac) != 2 {
		return fmt.Errorf("invalid cents %q", b)
	}
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return err
	}
	f, err := strconv.ParseInt(frac, 10, 64)
	if err != nil || f < 0 {
		return fmt.Errorf("invalid cents %q", b)
	}
	total := w*100 + f
	if neg {
		total = -total
	}
	*c = cents(total)
	return nil
}

// ptrText implements TextMarshaler only on a pointer receiver.
type ptrText struct{ Value string }

func (p *ptrText) MarshalText() ([]byte, error) { return []byte("[" + p.Value + "]"), nil }
func (p *ptrText) UnmarshalText(b []byte) error {
	s := string(b)
	if !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") {
		return fmt.Errorf("missing brackets in %q", s)
	}
	p.Value = s[1 : len(s)-1]
	return nil
}

type writeOnlyText struct{ S string }

func (w writeOnlyText) MarshalText() ([]byte, error) {
	if w.S == "fail" {
		return nil, errors.New("marshal boom")
	}
	if w.S == "badutf8" {
		return []byte{0xff}, nil
	}
	return []byte(w.S), nil
}

type readOnlyText struct{ S string }

func (r *readOnlyText) UnmarshalText(b []byte) error {
	r.S = string(b)
	return nil
}

func TestCodecRoundTripAndTypes(t *testing.T) {
	if got := csv.Codec.ContentType(); got != "text/csv" {
		t.Fatalf("ContentType = %q", got)
	}

	type Audit struct {
		CreatedAt time.Time `csv:"created_at"`
		Shadowed  string    `csv:"shadowed"`
	}
	type fullRow struct {
		Audit
		Shadowed  string        `csv:"shadowed"`
		Bool      bool          `csv:"bool"`
		I8        int8          `csv:"i8"`
		I64       int64         `csv:"i64"`
		U8        uint8         `csv:"u8"`
		U64       uint64        `csv:"u64"`
		F32       float32       `csv:"f32"`
		F64       float64       `csv:"f64"`
		Raw       []byte        `csv:"raw"`
		Dur       time.Duration `csv:"dur"`
		Day       time.Time     `csv:"day,date"`
		Addr      netip.Addr    `csv:"addr"`
		Amount    cents         `csv:"amount"`
		PtrTag    ptrText       `csv:"ptr_tag"`
		OptStr    *string       `csv:"opt_str"`
		OptInt    *int          `csv:"opt_int"`
		OptTime   *time.Time    `csv:"opt_time"`
		OptMoney  *cents        `csv:"opt_money"`
		OmitInt   int           `csv:"omit_int,omitempty"`
		OmitTime  time.Time     `csv:"omit_time,omitempty"`
		OmitBytes []byte        `csv:"omit_bytes,omitempty"`
		DashCol   string        `csv:"-,"`
		Skip      string        `csv:"-"`
		unexp     string
	}

	ts := time.Date(2026, 5, 1, 14, 30, 5, 123456000, time.UTC)
	day := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	in := []fullRow{
		{
			Audit:     Audit{CreatedAt: ts, Shadowed: "inner"},
			Shadowed:  "outer",
			Bool:      true,
			I8:        -42,
			I64:       -9876543210,
			U8:        200,
			U64:       12345678901234,
			F32:       -1.5,
			F64:       3.141592653589793,
			Raw:       []byte("hello, \"world\""),
			Dur:       -5*time.Minute + 30*time.Second,
			Day:       day,
			Addr:      netip.MustParseAddr("192.0.2.1"),
			Amount:    -1234,
			PtrTag:    ptrText{Value: "v1"},
			OptStr:    new("present"),
			OptInt:    new(7),
			OptTime:   new(ts),
			OptMoney:  new(cents(-99)),
			OmitInt:   5,
			OmitTime:  ts,
			OmitBytes: []byte("nonempty"),
			DashCol:   "dash-val",
			Skip:      "ignored",
			unexp:     "private",
		},
		{
			CreatedAt: ts,
			Shadowed:  "row2",
			Day:       day,
			Addr:      netip.MustParseAddr("::1"),
			Amount:    500,
			PtrTag:    ptrText{Value: "v2"},
			DashCol:   "",
		},
	}

	data, err := csv.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	// Verify header order preserves declaration order including promoted Audit fields.
	headerLine, _, _ := strings.Cut(string(data), "\n")
	wantHeader := "created_at,shadowed,bool,i8,i64,u8,u64,f32,f64,raw,dur,day,addr,amount,ptr_tag,opt_str,opt_int,opt_time,opt_money,omit_int,omit_time,omit_bytes,-"
	if headerLine != wantHeader {
		t.Fatalf("header =\n%s\nwant:\n%s", headerLine, wantHeader)
	}

	var got []fullRow
	if err := csv.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	// Skipped, private, and shadowed inner fields are not serialized.
	want := slices.Clone(in)
	want[0].Audit.Shadowed = ""
	want[0].Skip = ""
	want[0].unexp = ""
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}

	// Pointer to slice on Marshal, and codec.Decode.
	dataPtr, err := csv.Codec.Marshal(&in)
	if err != nil || !bytes.Equal(dataPtr, data) {
		t.Fatalf("Marshal(&in) = %q, %v", dataPtr, err)
	}
	decoded, err := codec.Decode[[]fullRow](csv.Codec, data)
	if err != nil || !reflect.DeepEqual(decoded, want) {
		t.Fatalf("codec.Decode = %+v, %v", decoded, err)
	}

	// Pointer rows []*order.
	ptrs := []*order{{1, "tea", 2}, {2, "cup", 4}}
	pData, err := csv.Marshal(ptrs)
	if err != nil {
		t.Fatal(err)
	}
	var gotPtrs []*order
	if err := csv.Unmarshal(pData, &gotPtrs); err != nil || !reflect.DeepEqual(gotPtrs, ptrs) {
		t.Fatalf("pointer rows = %+v, %v", gotPtrs, err)
	}

	// Empty and nil slices produce header-only CSV and round-trip to empty slice.
	for _, empty := range [][]order{nil, {}} {
		d, err := csv.Marshal(empty)
		if err != nil || string(d) != "order_id,sku,units\n" {
			t.Fatalf("empty Marshal = %q, %v", d, err)
		}
		var out []order
		if err := csv.Unmarshal(d, &out); err != nil || len(out) != 0 || out == nil {
			t.Fatalf("empty Unmarshal = %#v, %v", out, err)
		}
	}

	// Projection: subset of columns in different order, unknown columns ignored,
	// absent column keeps zero value.
	type projected struct {
		Units   int32  `csv:"units"`
		Missing string `csv:"missing"`
		ID      int64  `csv:"order_id"`
	}
	var proj []projected
	if err := csv.Unmarshal(pData, &proj); err != nil {
		t.Fatal(err)
	}
	wantProj := []projected{{Units: 2, ID: 1}, {Units: 4, ID: 2}}
	if !slices.Equal(proj, wantProj) {
		t.Fatalf("projected = %+v, want %+v", proj, wantProj)
	}
}

func TestFormulaProtection(t *testing.T) {
	type cell struct {
		Text  string        `csv:"text"`
		Raw   []byte        `csv:"raw"`
		Money cents         `csv:"money"`
		Num   int64         `csv:"num"`
		Flt   float64       `csv:"flt"`
		Dur   time.Duration `csv:"dur"`
	}

	cases := []struct {
		text    string
		escaped bool
	}{
		{"=SUM(A1:A2)", true},
		{"+cmd|' /C calc'!A0", true},
		{"-1+1", true},
		{"-cmd|' /C calc'!A0", true},
		{"-", true},
		{"--flag", true},
		{"-12.", true},
		{"-.5", true},
		{"-1a", true},
		{"-1.2.3", true},
		{"@SUM(1+1)", true},
		{"\t=1+1", true},
		{"\r=1+1", true},
		// Plain negative numbers and normal text are safe.
		{"-42", false},
		{"-12.34", false},
		{"-0", false},
		{"hello", false},
		{"", false},
	}

	// Default EscapeFormulas policy.
	for _, tc := range cases {
		in := []cell{{
			Text:  tc.text,
			Raw:   []byte(tc.text),
			Money: -1234,
			Num:   -42,
			Flt:   -3.14,
			Dur:   -5 * time.Second,
		}}
		data, err := csv.Marshal(in)
		if err != nil {
			t.Fatalf("%q: Marshal: %v", tc.text, err)
		}
		var out []cell
		if err := csv.Unmarshal(data, &out); err != nil {
			t.Fatalf("%q: Unmarshal: %v", tc.text, err)
		}
		wantText := tc.text
		if tc.escaped {
			wantText = "'" + tc.text
		}
		if out[0].Text != wantText || string(out[0].Raw) != wantText {
			t.Errorf("%q: got text=%q raw=%q, want %q", tc.text, out[0].Text, out[0].Raw, wantText)
		}
		if out[0].Money != -1234 || out[0].Num != -42 || out[0].Flt != -3.14 || out[0].Dur != -5*time.Second {
			t.Errorf("%q: numeric/money/duration altered: %+v", tc.text, out[0])
		}
	}

	// AllowFormulas preserves all strings losslessly.
	allowCodec, err := csv.NewCodec(csv.CodecConfig{
		Writer: csv.WriterConfig{Formulas: csv.AllowFormulas},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		in := []cell{{Text: tc.text, Num: -1}}
		data, err := allowCodec.Marshal(in)
		if err != nil {
			t.Fatalf("AllowFormulas %q: %v", tc.text, err)
		}
		var out []cell
		if err := allowCodec.Unmarshal(data, &out); err != nil {
			t.Fatalf("AllowFormulas Unmarshal %q: %v", tc.text, err)
		}
		if out[0].Text != tc.text {
			t.Errorf("AllowFormulas %q: got %q", tc.text, out[0].Text)
		}
	}

	// RejectFormulas refuses formula trigger cells and allows safe values.
	rejectCodec, err := csv.NewCodec(csv.CodecConfig{
		Writer: csv.WriterConfig{Formulas: csv.RejectFormulas},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		in := []cell{{Text: tc.text, Money: -1234, Num: -42, Flt: -3.14, Dur: -5 * time.Second}}
		_, err := rejectCodec.Marshal(in)
		if tc.escaped && err == nil {
			t.Errorf("RejectFormulas accepted %q", tc.text)
		}
		if !tc.escaped && err != nil {
			t.Errorf("RejectFormulas rejected safe value %q: %v", tc.text, err)
		}
	}
}

func TestBOMAndExcelExport(t *testing.T) {
	type customer struct {
		ID   int    `csv:"id"`
		Name string `csv:"name"`
		Note string `csv:"note"`
	}
	excel, err := csv.NewCodec(csv.CodecConfig{
		Writer: csv.WriterConfig{WriteBOM: true, UseCRLF: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	in := []customer{{1, "张三", "北京"}, {2, "李四", "上海"}}
	data, err := excel.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	bom := []byte{0xEF, 0xBB, 0xBF}
	if !bytes.HasPrefix(data, bom) {
		t.Fatalf("missing UTF-8 BOM: %x", data[:min(len(data), 6)])
	}
	if !strings.Contains(string(data), "\r\n") {
		t.Fatalf("missing CRLF: %q", data)
	}
	var got []customer
	if err := csv.Unmarshal(data, &got); err != nil || !slices.Equal(got, in) {
		t.Fatalf("BOM round trip = %+v, %v", got, err)
	}

	// Quoted first header preceded by UTF-8 BOM.
	quotedBOM := append(slices.Clone(bom), []byte("\"id\",\"name\",\"note\"\n1,\"王五\",\"深圳\"\n")...)
	if err := csv.Unmarshal(quotedBOM, &got); err != nil || len(got) != 1 || got[0].Name != "王五" {
		t.Fatalf("quoted BOM = %+v, %v", got, err)
	}

	// BOM-only file fails with missing header when headers are expected.
	if err := csv.Unmarshal(bom, &got); !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("BOM-only with header = %v", err)
	}
	// BOM-only file with NoHeader yields 0 rows.
	noHdr, err := csv.NewCodec(csv.CodecConfig{Reader: csv.ReaderConfig{NoHeader: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := noHdr.Unmarshal(bom, &got); err != nil || len(got) != 0 {
		t.Fatalf("BOM-only NoHeader = %+v, %v", got, err)
	}

	// Empty writer with WriteBOM still emits BOM + header on Close.
	var buf bytes.Buffer
	w, err := csv.NewWriter[customer](&buf, csv.WriterConfig{WriteBOM: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), append(slices.Clone(bom), []byte("id,name,note\n")...)) {
		t.Fatalf("empty BOM close = %q", buf.Bytes())
	}

	// Short input (< 3 bytes) doesn't break BOM peeking.
	type single struct {
		A string `csv:"a"`
	}
	var s []single
	if err := csv.Unmarshal([]byte("a"), &s); err != nil || len(s) != 0 {
		t.Fatalf("short header = %+v, %v", s, err)
	}
}

func TestDelimitersCommentsAndNoHeader(t *testing.T) {
	// TSV round-trip.
	tsv, err := csv.NewCodec(csv.CodecConfig{
		Writer: csv.WriterConfig{Comma: '\t'},
		Reader: csv.ReaderConfig{Comma: '\t'},
	})
	if err != nil {
		t.Fatal(err)
	}
	in := []order{{1, "green,tea", 3}, {2, "mug", 5}}
	data, err := tsv.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "order_id\tsku\tunits\n1\tgreen,tea\t3\n2\tmug\t5\n" {
		t.Fatalf("TSV output = %q", data)
	}
	var got []order
	if err := tsv.Unmarshal(data, &got); err != nil || !slices.Equal(got, in) {
		t.Fatalf("TSV round trip = %+v, %v", got, err)
	}

	// Comment, TrimLeadingSpace, LazyQuotes.
	semicolon, err := csv.NewCodec(csv.CodecConfig{
		Reader: csv.ReaderConfig{
			Comma:            ';',
			Comment:          '#',
			TrimLeadingSpace: true,
			LazyQuotes:       true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := "# exported report\norder_id; sku; units\n# first\n10; a\"b; 4\n"
	if err := semicolon.Unmarshal([]byte(raw), &got); err != nil || len(got) != 1 || got[0] != (order{10, `a"b`, 4}) {
		t.Fatalf("semicolon options = %+v, %v", got, err)
	}

	// NoHeader positional write and read.
	noHdr, err := csv.NewCodec(csv.CodecConfig{
		Writer: csv.WriterConfig{NoHeader: true},
		Reader: csv.ReaderConfig{NoHeader: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err = noHdr.Marshal(in)
	if err != nil || string(data) != "1,\"green,tea\",3\n2,mug,5\n" {
		t.Fatalf("NoHeader Marshal = %q, %v", data, err)
	}
	if err := noHdr.Unmarshal(data, &got); err != nil || !slices.Equal(got, in) {
		t.Fatalf("NoHeader Unmarshal = %+v, %v", got, err)
	}

	r, err := csv.NewReader[order](bytes.NewReader(data), csv.ReaderConfig{NoHeader: true})
	if err != nil {
		t.Fatal(err)
	}
	if h := r.Headers(); h != nil {
		t.Fatalf("NoHeader Headers() = %v, want nil", h)
	}
	r.Close()
}

func TestStrictHeadersAndRowErrors(t *testing.T) {
	type record struct {
		ID   int64   `csv:"id"`
		Name string  `csv:"name"`
		Note *string `csv:"note"`
	}
	strict, err := csv.NewCodec(csv.CodecConfig{
		Reader: csv.ReaderConfig{StrictHeaders: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Missing optional pointer column is allowed in StrictHeaders mode.
	var got []record
	if err := strict.Unmarshal([]byte("id,name\n1,alice\n"), &got); err != nil || len(got) != 1 || got[0].Note != nil {
		t.Fatalf("strict optional missing = %+v, %v", got, err)
	}

	// Unknown column rejected in StrictHeaders mode.
	err = strict.Unmarshal([]byte("id,name,extra\n1,alice,x\n"), &got)
	re, ok := errors.AsType[*csv.RowError](err)
	if !ok || re.Row != 0 || re.Column != "extra" || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("unknown column err = %v", err)
	}
	if code, _ := errs.Code.From(err); code != "CODEC_MALFORMED" {
		t.Fatalf("code = %q", code)
	}

	// Missing required non-pointer column rejected in StrictHeaders mode.
	err = strict.Unmarshal([]byte("id\n1\n"), &got)
	re, ok = errors.AsType[*csv.RowError](err)
	if !ok || re.Row != 0 || re.Column != "name" || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("missing required column err = %v", err)
	}

	// Duplicate header column is always rejected, even when StrictHeaders is false.
	err = csv.Unmarshal([]byte("id,name,id\n1,alice,2\n"), &got)
	re, ok = errors.AsType[*csv.RowError](err)
	if !ok || re.Row != 0 || re.Column != "id" || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("duplicate header err = %v", err)
	}

	// Missing header row (empty input).
	for _, empty := range []string{"", "\n"} {
		err = csv.Unmarshal([]byte(empty), &got)
		re, ok = errors.AsType[*csv.RowError](err)
		if !ok || re.Row != 0 || re.Column != "" || !errors.Is(err, codec.ErrMalformed) {
			t.Fatalf("empty input %q err = %v", empty, err)
		}
	}

	// Multiline quoted value shifts source line ahead of data row number.
	multi := "id,name,note\n1,\"line1\nline2\",ok\n2,bob,ok\nbad,carol,ok\n"
	err = csv.Unmarshal([]byte(multi), &got)
	re, ok = errors.AsType[*csv.RowError](err)
	if !ok || re.Row != 3 || re.Line != 5 || re.Column != "id" || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("multiline err = %+v (%v), want row=3 line=5 col=id", re, err)
	}
	if !strings.Contains(err.Error(), `row 3 (line 5) column "id"`) {
		t.Fatalf("unexpected error string: %s", err.Error())
	}

	// Parse error in header and data rows (unclosed quote / wrong field count).
	err = csv.Unmarshal([]byte("\"unclosed\n"), &got)
	re, ok = errors.AsType[*csv.RowError](err)
	if !ok || re.Row != 0 || re.Line != 1 || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("header parse err = %+v (%v)", re, err)
	}
	err = csv.Unmarshal([]byte("id,name\n1,alice,extra\n"), &got)
	re, ok = errors.AsType[*csv.RowError](err)
	if !ok || re.Row != 1 || re.Line != 2 || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("field count err = %+v (%v)", re, err)
	}

	// Invalid UTF-8 in header, bound cell, and unbound cell.
	for _, badUTF8 := range []string{
		"id,\xff\n1,a\n",
		"id,name\n1,\xff\n",
		"id,extra\n1,\xff\n",
	} {
		err = csv.Unmarshal([]byte(badUTF8), &got)
		if !errors.Is(err, codec.ErrMalformed) {
			t.Errorf("invalid UTF-8 %q accepted: %v", badUTF8, err)
		}
	}

	// Exercise RowError.Error() branches without line / without column.
	for _, tc := range []struct {
		err  csv.RowError
		want string
	}{
		{csv.RowError{Row: 0, Err: errors.New("x")}, "csv: header: x"},
		{csv.RowError{Row: 0, Line: 1, Err: errors.New("x")}, "csv: header (line 1): x"},
		{csv.RowError{Row: 0, Column: "c", Err: errors.New("x")}, `csv: header column "c": x`},
		{csv.RowError{Row: 2, Line: 4, Column: "c", Err: errors.New("x")}, `csv: row 2 (line 4) column "c": x`},
		{csv.RowError{Row: 2, Line: 4, Err: errors.New("x")}, "csv: row 2 (line 4): x"},
		{csv.RowError{Row: 2, Column: "c", Err: errors.New("x")}, `csv: row 2 column "c": x`},
		{csv.RowError{Row: 2, Err: errors.New("x")}, "csv: row 2: x"},
	} {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("RowError.Error() = %q, want %q", got, tc.want)
		}
	}
}

func TestParseValueErrors(t *testing.T) {
	type typesRow struct {
		B   bool          `csv:"b"`
		I8  int8          `csv:"i8"`
		U8  uint8         `csv:"u8"`
		F32 float32       `csv:"f32"`
		Dur time.Duration `csv:"dur"`
		TS  time.Time     `csv:"ts"`
		Day time.Time     `csv:"day,date"`
		Amt cents         `csv:"amt"`
	}
	base := func(col, val string) []byte {
		return []byte(col + ",_\n" + val + ",1\n")
	}
	bad := []struct {
		col, val string
	}{
		{"b", "maybe"},
		{"b", ""},
		{"i8", "notanint"},
		{"i8", "999"},
		{"u8", "-1"},
		{"u8", "300"},
		{"f32", "nope"},
		{"f32", "1e50"},
		{"f32", "1e-60"},     // underflows float32 to 0
		{"f32", "0x1p-2000"}, // hex float underflows to 0
		{"dur", "forever"},
		{"ts", "not-a-time"},
		{"ts", "2026-01-01T00:00:00+24:00"},
		{"ts", "2026-01-01T00:00:00+05:60"},
		{"day", "2026/01/01"},
		{"amt", "bad-cents"},
	}
	for _, tc := range bad {
		var out []typesRow
		err := csv.Unmarshal(base(tc.col, tc.val), &out)
		re, ok := errors.AsType[*csv.RowError](err)
		if !ok || re.Column != tc.col || !errors.Is(err, codec.ErrMalformed) {
			t.Errorf("%s=%q -> %v", tc.col, tc.val, err)
		}
	}

	// Exact zero float literals with exponents are valid.
	var out []typesRow
	if err := csv.Unmarshal([]byte("f32\n-0e9\n0x0p0\n"), &out); err != nil || len(out) != 2 || out[0].F32 != 0 || out[1].F32 != 0 {
		t.Fatalf("zero floats = %+v, %v", out, err)
	}
}

func TestStreamingWriterAndReader(t *testing.T) {
	var buf bytes.Buffer
	w, err := csv.NewWriter[order](&buf, csv.WriterConfig{})
	if err != nil {
		t.Fatal(err)
	}
	// Empty Write is a no-op.
	if n, err := w.Write(nil); n != 0 || err != nil {
		t.Fatalf("empty Write = %d, %v", n, err)
	}
	if n, err := w.Write([]order{{1, "a", 10}, {2, "b", 20}}); n != 2 || err != nil {
		t.Fatalf("Write 1 = %d, %v", n, err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write([]order{{3, "c", 30}}); n != 1 || err != nil {
		t.Fatalf("Write 2 = %d, %v", n, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// Operations after Close fail.
	if _, err := w.Write([]order{{4, "d", 40}}); err == nil {
		t.Error("Write after Close succeeded")
	}
	if err := w.Flush(); err == nil {
		t.Error("Flush after Close succeeded")
	}
	if err := w.Close(); err == nil {
		t.Error("second Close succeeded")
	}

	// Reader.Headers returns a defensive copy.
	r, err := csv.NewReader[order](bytes.NewReader(buf.Bytes()), csv.ReaderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	hdr := r.Headers()
	if !slices.Equal(hdr, []string{"order_id", "sku", "units"}) {
		t.Fatalf("Headers = %v", hdr)
	}
	hdr[0] = "mutated"
	if r.Headers()[0] != "order_id" {
		t.Fatal("Headers did not return a copy")
	}

	// Read with empty slice does not advance.
	if n, err := r.Read(nil); n != 0 || err != nil {
		t.Fatalf("Read(nil) = %d, %v", n, err)
	}
	// Batched Read.
	batch := make([]order, 2)
	n, err := r.Read(batch)
	if n != 2 || err != nil {
		t.Fatalf("Read 1 = %d, %v", n, err)
	}
	n, err = r.Read(batch)
	if n != 1 || !errors.Is(err, io.EOF) || batch[0].ID != 3 {
		t.Fatalf("Read 2 = %d, %v, %+v", n, err, batch[:n])
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Read(batch); err == nil {
		t.Error("Read after Close succeeded")
	}
	// Second Close is idempotent.
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	// Reader.All full iteration and early break.
	r2, err := csv.NewReader[order](bytes.NewReader(buf.Bytes()), csv.ReaderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	var all []order
	for row, err := range r2.All() {
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, row)
	}
	if len(all) != 3 || all[2].ID != 3 {
		t.Fatalf("All = %+v", all)
	}
	if _, err := r2.Read(batch); err == nil {
		t.Error("All did not close reader on completion")
	}

	r3, err := csv.NewReader[order](bytes.NewReader(buf.Bytes()), csv.ReaderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	var first order
	for row, err := range r3.All() {
		if err != nil {
			t.Fatal(err)
		}
		first = row
		break
	}
	if first.ID != 1 {
		t.Fatalf("early break first = %+v", first)
	}
	if _, err := r3.Read(batch); err == nil {
		t.Error("All did not close reader on early break")
	}

	// Reader.All yields rows before an error, then yields the error and stops.
	badCSV := "order_id,sku,units\n1,a,1\n2,b,bad\n3,c,3\n"
	r4, err := csv.NewReader[order](strings.NewReader(badCSV), csv.ReaderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	var seen []order
	var gotErr error
	for row, err := range r4.All() {
		if err != nil {
			gotErr = err
			continue
		}
		seen = append(seen, row)
	}
	if len(seen) != 1 || seen[0].ID != 1 || !errors.Is(gotErr, codec.ErrMalformed) {
		t.Fatalf("All mid-stream error: seen=%+v err=%v", seen, gotErr)
	}
}

func TestPointerStreamAndIOErrors(t *testing.T) {
	var buf bytes.Buffer
	w, err := csv.NewWriter[*order](&buf, csv.WriterConfig{})
	if err != nil {
		t.Fatal(err)
	}
	rows := []*order{{12, "tea", 2}}
	if n, err := w.Write(append(slices.Clone(rows), nil)); n != 0 || !errors.Is(err, codec.ErrUnsupportedType) {
		t.Fatalf("nil row Write = %d, %v", n, err)
	}
	if n, err := w.Write(rows); n != 1 || err != nil {
		t.Fatalf("Write after rejected nil = %d, %v", n, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := csv.NewReader[*order](bytes.NewReader(buf.Bytes()), csv.ReaderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := make([]*order, 2)
	n, err := r.Read(got)
	if !errors.Is(err, io.EOF) || n != 1 || !reflect.DeepEqual(got[:n], rows) {
		t.Fatalf("pointer Read = %d, %v, %+v", n, err, got[:n])
	}

	// Underlying io.Reader errors do NOT match codec.ErrMalformed.
	ioBoom := errors.New("disk failure")
	_, err = csv.NewReader[order](failReader{err: ioBoom}, csv.ReaderConfig{})
	if !errors.Is(err, ioBoom) || errors.Is(err, codec.ErrMalformed) || !strings.Contains(err.Error(), "disk failure") {
		t.Fatalf("NewReader io error = %v", err)
	}
	rFail, err := csv.NewReader[order](io.MultiReader(strings.NewReader("order_id,sku,units\n"), failReader{err: ioBoom}), csv.ReaderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = rFail.Read(make([]order, 1))
	if !errors.Is(err, ioBoom) || errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("Read io error = %v", err)
	}

	// Underlying io.Writer errors on BOM, Flush, and Close, plus sticky error.
	wBOM, err := csv.NewWriter[order](failWriter{err: ioBoom}, csv.WriterConfig{WriteBOM: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wBOM.Write([]order{{1, "a", 1}}); !errors.Is(err, ioBoom) {
		t.Fatalf("BOM write err = %v", err)
	}
	if _, err := wBOM.Write([]order{{1, "a", 1}}); !errors.Is(err, ioBoom) {
		t.Fatalf("sticky write err = %v", err)
	}
	if err := wBOM.Flush(); !errors.Is(err, ioBoom) {
		t.Fatalf("sticky flush err = %v", err)
	}
	if err := wBOM.Close(); !errors.Is(err, ioBoom) {
		t.Fatalf("sticky close err = %v", err)
	}

	wFlush, err := csv.NewWriter[order](failWriter{err: ioBoom}, csv.WriterConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wFlush.Write([]order{{1, "a", 1}}); err != nil {
		t.Fatal(err) // buffered in csv.Writer
	}
	if err := wFlush.Flush(); !errors.Is(err, ioBoom) {
		t.Fatalf("Flush io err = %v", err)
	}

	wClose, err := csv.NewWriter[order](failWriter{err: ioBoom}, csv.WriterConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wClose.Close(); !errors.Is(err, ioBoom) {
		t.Fatalf("Close io err = %v", err)
	}
}

type failReader struct{ err error }

func (f failReader) Read([]byte) (int, error) { return 0, f.err }

type failWriter struct{ err error }

func (f failWriter) Write([]byte) (int, error) { return 0, f.err }

func TestBudgetsAndLimits(t *testing.T) {
	// Default 64x / 1 MiB destination allocation budget stops wide-struct amplification.
	type wide struct {
		ID  int             `csv:"id"`
		Pad [600 << 10]byte `csv:"-"`
	}
	smallInput := []byte("id\n1\n2\n")
	if _, err := codec.Decode[[]wide](csv.Codec, smallInput); !errors.Is(err, codec.ErrMalformed) ||
		err.Error() != "codec: decode: destination allocation limit exceeded" {
		t.Fatalf("wide struct decode = %v", err)
	}

	// Explicit MaxBytes caps rows, pointers, and strings.
	type entry struct {
		Name *string `csv:"name"`
	}
	capped, err := csv.NewCodec(csv.CodecConfig{MaxBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	var entries []entry
	if err := capped.Unmarshal([]byte("name\n"+strings.Repeat("x", 200)+"\n"), &entries); !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("MaxBytes string = %v", err)
	}
	// Pointer field allocation exceeds tiny MaxBytes.
	tinyCap, err := csv.NewCodec(csv.CodecConfig{MaxBytes: 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := tinyCap.Unmarshal([]byte("name\na\n"), &entries); !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("MaxBytes pointer = %v", err)
	}

	// MaxRows accepts exact limit and rejects limit+1.
	rowCap, err := csv.NewCodec(csv.CodecConfig{
		Reader: csv.ReaderConfig{MaxRows: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	var orders []order
	if err := rowCap.Unmarshal([]byte("order_id,sku,units\n1,a,1\n2,b,2\n"), &orders); err != nil || len(orders) != 2 {
		t.Fatalf("exact MaxRows = %d, %v", len(orders), err)
	}
	err = rowCap.Unmarshal([]byte("order_id,sku,units\n1,a,1\n2,b,2\n3,c,3\n"), &orders)
	re, ok := errors.AsType[*csv.RowError](err)
	if !ok || re.Row != 3 || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("exceed MaxRows = %v", err)
	}

	// MaxRowBytes allows many small rows totaling more than MaxRowBytes.
	var many strings.Builder
	many.WriteString("order_id,sku,units\n")
	for i := range 50 {
		fmt.Fprintf(&many, "%d,item,1\n", i)
	}
	smallRowLimit, err := csv.NewCodec(csv.CodecConfig{
		Reader: csv.ReaderConfig{MaxRowBytes: 64},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := smallRowLimit.Unmarshal([]byte(many.String()), &orders); err != nil || len(orders) != 50 {
		t.Fatalf("many small rows = %d, %v", len(orders), err)
	}

	// Single record over MaxRowBytes (short overrun caught after Read).
	err = smallRowLimit.Unmarshal([]byte("order_id,sku,units\n1,"+strings.Repeat("a", 80)+",1\n"), &orders)
	re, ok = errors.AsType[*csv.RowError](err)
	if !ok || re.Row != 1 || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("short MaxRowBytes overrun = %v", err)
	}

	// Huge unclosed-quote record aborts before reading entire stream.
	huge := io.MultiReader(
		strings.NewReader("order_id,sku,units\n1,\""),
		io.LimitReader(infiniteA{}, 10<<20),
	)
	rHuge, err := csv.NewReader[order](huge, csv.ReaderConfig{MaxRowBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	_, err = rHuge.Read(make([]order, 1))
	re, ok = errors.AsType[*csv.RowError](err)
	if !ok || re.Row != 1 || !errors.Is(err, codec.ErrMalformed) {
		t.Fatalf("huge unclosed quote = %v", err)
	}

	// MaxRowBytes == math.MaxInt64 does not overflow.
	rMax, err := csv.NewReader[order](strings.NewReader("order_id,sku,units\n1,a,2\n"), csv.ReaderConfig{MaxRowBytes: math.MaxInt64})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]order, 2)
	if n, err := rMax.Read(out); n != 1 || !errors.Is(err, io.EOF) {
		t.Fatalf("MaxInt64 MaxRowBytes = %d, %v", n, err)
	}
}

type infiniteA struct{}

func (infiniteA) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

func TestUnsupportedTypesAndConfigErrors(t *testing.T) {
	type invalidOpt struct {
		ID int `csv:"id,bogus"`
	}
	type dateOnInt struct {
		ID int `csv:"id,date"`
	}
	type dup struct {
		A int `csv:"x"`
		B int `csv:"x"`
	}
	type E1 struct{ X int }
	type E2 struct{ X int }
	type ambig struct {
		E1
		E2
	}
	type dblPtr struct {
		P **int
	}
	type badSlice struct {
		S []int
	}

	for _, v := range []any{
		nil,
		42,
		(*[]order)(nil),
		[]int{1},
		[]struct{}{},
		[]**order{},
		[]invalidOpt{},
		[]dateOnInt{},
		[]dup{},
		[]ambig{},
		[]dblPtr{},
		[]badSlice{},
		[]struct{ C chan int }{},
		[]struct{ R readOnlyText }{},
	} {
		if _, err := csv.Marshal(v); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("Marshal(%T) = %v, want ErrUnsupportedType", v, err)
		}
	}

	var ints []int
	for _, target := range []any{
		nil,
		(*[]order)(nil),
		new(int),
		ints,
		&ints,
		new([]struct{}),
		new([]struct{ W writeOnlyText }),
		new([]struct{ C chan int }),
	} {
		if err := csv.Unmarshal([]byte("a\n1\n"), target); !errors.Is(err, codec.ErrUnsupportedType) {
			t.Errorf("Unmarshal into %T = %v, want ErrUnsupportedType", target, err)
		}
	}

	// Write-time value errors: invalid UTF-8, sub-minute UTC offset, TextMarshaler error, year > 9999.
	if _, err := csv.Marshal([]order{{1, string([]byte{0xff}), 1}}); err == nil {
		t.Error("accepted invalid UTF-8 string on write")
	}
	type byteRow struct {
		B []byte `csv:"b"`
	}
	if _, err := csv.Marshal([]byteRow{{[]byte{0xff}}}); err == nil {
		t.Error("accepted invalid UTF-8 []byte on write")
	}
	type timeRow struct {
		T time.Time `csv:"t"`
	}
	subMin := time.Date(2026, 1, 1, 0, 0, 0, 0, time.FixedZone("odd", 90))
	if _, err := csv.Marshal([]timeRow{{subMin}}); err == nil {
		t.Error("accepted sub-minute UTC offset")
	}
	if _, err := csv.Marshal([]timeRow{{time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}); err == nil {
		t.Error("accepted year 10000 RFC 3339 time")
	}
	type woRow struct {
		W writeOnlyText `csv:"w"`
	}
	if _, err := csv.Marshal([]woRow{{writeOnlyText{"fail"}}}); err == nil {
		t.Error("ignored TextMarshaler error")
	}
	if _, err := csv.Marshal([]woRow{{writeOnlyText{"badutf8"}}}); err == nil {
		t.Error("accepted invalid UTF-8 from TextMarshaler")
	}

	// Invalid configs for NewWriter, NewReader, NewCodec.
	for _, tc := range []struct {
		out io.Writer
		cfg csv.WriterConfig
	}{
		{nil, csv.WriterConfig{}},
		{io.Discard, csv.WriterConfig{Comma: '"'}},
		{io.Discard, csv.WriterConfig{Comma: '\n'}},
		{io.Discard, csv.WriterConfig{Comma: '\r'}},
		{io.Discard, csv.WriterConfig{Comma: utf8.RuneError}},
		{io.Discard, csv.WriterConfig{Formulas: csv.FormulaPolicy(99)}},
	} {
		if _, err := csv.NewWriter[order](tc.out, tc.cfg); err == nil {
			t.Errorf("NewWriter(%v, %+v) succeeded", tc.out, tc.cfg)
		}
	}
	if _, err := csv.NewWriter[int](io.Discard, csv.WriterConfig{}); !errors.Is(err, codec.ErrUnsupportedType) {
		t.Errorf("NewWriter[int] = %v", err)
	}

	for _, tc := range []struct {
		in  io.Reader
		cfg csv.ReaderConfig
	}{
		{nil, csv.ReaderConfig{}},
		{strings.NewReader(""), csv.ReaderConfig{Comma: '"'}},
		{strings.NewReader(""), csv.ReaderConfig{Comment: '"'}},
		{strings.NewReader(""), csv.ReaderConfig{Comma: ';', Comment: ';'}},
		{strings.NewReader(""), csv.ReaderConfig{MaxRowBytes: -1}},
		{strings.NewReader(""), csv.ReaderConfig{MaxRows: -1}},
	} {
		if _, err := csv.NewReader[order](tc.in, tc.cfg); err == nil {
			t.Errorf("NewReader(%v, %+v) succeeded", tc.in, tc.cfg)
		}
	}
	if _, err := csv.NewReader[int](strings.NewReader(""), csv.ReaderConfig{}); !errors.Is(err, codec.ErrUnsupportedType) {
		t.Errorf("NewReader[int] = %v", err)
	}

	for _, cfg := range []csv.CodecConfig{
		{MaxBytes: -1},
		{Writer: csv.WriterConfig{Comma: '"'}},
		{Reader: csv.ReaderConfig{MaxRows: -1}},
	} {
		if _, err := csv.NewCodec(cfg); err == nil {
			t.Errorf("NewCodec(%+v) succeeded", cfg)
		}
	}
}

func TestConcurrentCodec(t *testing.T) {
	in := []order{{1, "tea", 2}, {2, "cup", 4}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				data, err := csv.Codec.Marshal(in)
				if err != nil {
					t.Errorf("Marshal: %v", err)
					return
				}
				var out []order
				if err := csv.Codec.Unmarshal(data, &out); err != nil || !slices.Equal(out, in) {
					t.Errorf("Unmarshal: %+v, %v", out, err)
					return
				}
			}
		})
	}
	wg.Wait()
}
