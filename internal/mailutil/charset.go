package mailutil

import (
	"fmt"
	"io"
	"mime"
	"strings"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/transform"
)

// NewWordDecoder returns an RFC 2047 word decoder equipped with charset transcoding.
func NewWordDecoder() *mime.WordDecoder {
	return &mime.WordDecoder{CharsetReader: DecodeCharset}
}

// DecodeCharset wraps r to decode common email character sets into UTF-8.
func DecodeCharset(charset string, r io.Reader) (io.Reader, error) {
	cs := strings.Trim(strings.ToLower(strings.TrimSpace(charset)), `"'`)
	switch cs {
	case "", "utf-8", "utf8", "us-ascii", "ascii", "ansi_x3.4-1968":
		return r, nil
	case "iso-8859-1", "iso8859-1", "iso_8859-1", "latin1", "latin-1", "l1":
		return transform.NewReader(r, charmap.ISO8859_1.NewDecoder()), nil
	case "windows-1252", "cp1252", "x-cp1252":
		return transform.NewReader(r, charmap.Windows1252.NewDecoder()), nil
	case "gbk", "gb2312", "gb-2312", "gb_2312-80", "gb18030", "cp936", "x-gbk", "csgb2312", "chinese":
		return transform.NewReader(r, simplifiedchinese.GB18030.NewDecoder()), nil
	case "big5", "big-5", "csbig5", "x-x-big5":
		return transform.NewReader(r, traditionalchinese.Big5.NewDecoder()), nil
	default:
		return nil, fmt.Errorf("unsupported charset: %s", charset)
	}
}
