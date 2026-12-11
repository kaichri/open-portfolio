package imports

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const (
	DefaultMaxPDFBytes    = 10 * 1024 * 1024 // 10 MiB
	DefaultMaxPDFTextSize = 2 * 1024 * 1024  // 2 MiB extracted text cap
	DefaultPDFTimeout     = 10 * time.Second
)

// PdfTextExtractor abstracts local PDF text extraction (no external network services).
type PdfTextExtractor interface {
	ExtractText(ctx context.Context, pdfBytes []byte) (string, error)
	BackendName() string
}

// PopplerExtractor runs on-demand `pdftotext -layout` without a shell, strict timeout, and bounded output.
type PopplerExtractor struct {
	BinaryPath   string
	Timeout      time.Duration
	MaxFileBytes int
	MaxOutBytes  int
}

func NewPopplerExtractor() *PopplerExtractor {
	bin, _ := exec.LookPath("pdftotext")
	return &PopplerExtractor{
		BinaryPath:   bin,
		Timeout:      DefaultPDFTimeout,
		MaxFileBytes: DefaultMaxPDFBytes,
		MaxOutBytes:  DefaultMaxPDFTextSize,
	}
}

func (p *PopplerExtractor) Available() bool {
	return p.BinaryPath != ""
}

func (p *PopplerExtractor) BackendName() string {
	return "poppler-pdftotext"
}

func (p *PopplerExtractor) ExtractText(ctx context.Context, pdfBytes []byte) (string, error) {
	if p.BinaryPath == "" {
		return "", errors.New("pdftotext binary not available")
	}
	maxIn := p.MaxFileBytes
	if maxIn <= 0 {
		maxIn = DefaultMaxPDFBytes
	}
	if len(pdfBytes) == 0 || len(pdfBytes) > maxIn {
		return "", fmt.Errorf("pdf size %d outside allowed bounds (1..%d)", len(pdfBytes), maxIn)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		return "", errors.New("missing %PDF- header")
	}

	tmp, err := os.CreateTemp("", "openportfolio-pdf-*.pdf")
	if err != nil {
		return "", fmt.Errorf("create temp pdf: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	if _, err := tmp.Write(pdfBytes); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write temp pdf: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temp pdf: %w", err)
	}

	timeout := p.Timeout
	if timeout <= 0 {
		timeout = DefaultPDFTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Never invoke via shell; pass explicit "--" argument separator.
	cmd := exec.CommandContext(runCtx, p.BinaryPath, "-layout", "-enc", "UTF-8", "--", tmpPath, "-")
	var stdout, stderr limitedBuffer
	maxOut := p.MaxOutBytes
	if maxOut <= 0 {
		maxOut = DefaultMaxPDFTextSize
	}
	stdout.limit = maxOut
	stderr.limit = 32 * 1024
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("pdftotext failed: %w", err)
	}
	return stdout.buf.String(), nil
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.limit {
		return 0, fmt.Errorf("pdf text output exceeds limit of %d bytes", l.limit)
	}
	return l.buf.Write(p)
}

// PureGoSyntheticExtractor extracts literal text strings from uncompressed PDF 1.4 content streams.
// Used as fallback on developer machines without poppler-utils installed; containers always use PopplerExtractor.
type PureGoSyntheticExtractor struct {
	MaxFileBytes int
}

func (p *PureGoSyntheticExtractor) BackendName() string {
	return "pure-go-pdf-stream"
}

var pdfTextOpRe = regexp.MustCompile(`\(([^()\\]*(?:\\.[^()\\]*)*)\)\s*Tj`)

func (p *PureGoSyntheticExtractor) ExtractText(_ context.Context, pdfBytes []byte) (string, error) {
	maxIn := p.MaxFileBytes
	if maxIn <= 0 {
		maxIn = DefaultMaxPDFBytes
	}
	if len(pdfBytes) == 0 || len(pdfBytes) > maxIn {
		return "", fmt.Errorf("pdf size %d outside allowed bounds", len(pdfBytes))
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) || !bytes.Contains(pdfBytes, []byte("%%EOF")) {
		return "", errors.New("corrupt or invalid PDF structure")
	}
	matches := pdfTextOpRe.FindAllSubmatch(pdfBytes, -1)
	if len(matches) == 0 {
		return "", errors.New("no extractable text stream found in PDF")
	}
	var lines []string
	for _, m := range matches {
		s := string(m[1])
		s = strings.ReplaceAll(s, `\(`, "(")
		s = strings.ReplaceAll(s, `\)`, ")")
		s = strings.ReplaceAll(s, `\\`, `\`)
		lines = append(lines, s)
	}
	return strings.Join(lines, "\n"), nil
}

// NewAutoPdfExtractor prefers Poppler `pdftotext -layout` (always present in Docker image),
// falling back to PureGoSyntheticExtractor only when pdftotext is absent on local dev hosts.
func NewAutoPdfExtractor() PdfTextExtractor {
	pop := NewPopplerExtractor()
	if pop.Available() {
		return pop
	}
	return &PureGoSyntheticExtractor{MaxFileBytes: DefaultMaxPDFBytes}
}

// BuildSyntheticPDF creates a valid, standards-compliant PDF 1.4 document with exact xref offsets,
// readable by both Poppler `pdftotext -layout` and PureGoSyntheticExtractor.
func BuildSyntheticPDF(lines []string) []byte {
	var stream bytes.Buffer
	stream.WriteString("BT\n/F1 10 Tf\n50 780 Td\n14 TL\n")
	for i, line := range lines {
		escaped := strings.ReplaceAll(line, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `(`, `\(`)
		escaped = strings.ReplaceAll(escaped, `)`, `\)`)
		if i > 0 {
			stream.WriteString("T*\n")
		}
		fmt.Fprintf(&stream, "(%s) Tj\n", escaped)
	}
	stream.WriteString("ET\n")
	streamBytes := stream.Bytes()

	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.4\n")

	offsets := make([]int, 6)
	writeObj := func(id int, body string) {
		offsets[id] = pdf.Len()
		fmt.Fprintf(&pdf, "%d 0 obj\n%s\nendobj\n", id, body)
	}

	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	writeObj(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	writeObj(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>")
	writeObj(4, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	writeObj(5, fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(streamBytes), string(streamBytes)))

	xrefOffset := pdf.Len()
	pdf.WriteString("xref\n0 6\n0000000000 65535 f \n")
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&pdf, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&pdf, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xrefOffset)
	return pdf.Bytes()
}
