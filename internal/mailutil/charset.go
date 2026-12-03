package mailutil

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/transform"
)

// windows1252Extra maps bytes 0x80..0x9F in Windows-1252 to their Unicode code points.
var windows1252Extra = [32]rune{
	0x20AC, 0xFFFD, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021,
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0xFFFD, 0x017D, 0xFFFD,
	0xFFFD, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0xFFFD, 0x017E, 0x0178,
}

// NewWordDecoder returns a MIME RFC 2047 word decoder equipped with charset transcoding.
func NewWordDecoder() *mime.WordDecoder {
	return &mime.WordDecoder{
		CharsetReader: DecodeCharset,
	}
}

// DecodeCharset wraps r to decode common email character sets into UTF-8.
func DecodeCharset(charset string, r io.Reader) (io.Reader, error) {
	cs := strings.ToLower(strings.TrimSpace(charset))
	cs = strings.Trim(cs, `"'`)
	switch cs {
	case "", "utf-8", "utf8", "us-ascii", "ascii", "ansi_x3.4-1968":
		return r, nil
	case "iso-8859-1", "iso8859-1", "iso_8859-1", "latin1", "latin-1", "l1":
		return decodeSingleByteReader(r, false)
	case "windows-1252", "cp1252", "x-cp1252":
		return decodeSingleByteReader(r, true)
	case "gbk", "gb2312", "gb-2312", "gb_2312-80", "gb18030", "cp936", "x-gbk", "csgb2312", "chinese":
		return transform.NewReader(r, simplifiedchinese.GB18030.NewDecoder()), nil
	case "big5", "big-5", "csbig5", "x-x-big5":
		return transform.NewReader(r, traditionalchinese.Big5.NewDecoder()), nil
	default:
		return nil, fmt.Errorf("unsupported charset: %s", charset)
	}
}

func decodeSingleByteReader(r io.Reader, win1252 bool) (io.Reader, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Grow(len(raw) * 2)
	for _, b := range raw {
		var ru rune
		switch {
		case b < 0x80 || b >= 0xA0:
			ru = rune(b)
		case win1252:
			ru = windows1252Extra[b-0x80]
		default:
			ru = rune(b)
		}
		var buf [utf8.UTFMax]byte
		n := utf8.EncodeRune(buf[:], ru)
		out.Write(buf[:n])
	}
	return &out, nil
}
