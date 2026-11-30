package main

import (
	"bufio"
	"io"
	"os"

	"rsc.io/qr"
)

const (
	// qrQuietZone is the light border the QR spec asks for, in modules.
	qrQuietZone = 4
	// Pure black on pure white (256-color palette), set explicitly so dark
	// modules print dark on dark and light terminal themes alike.
	qrColors = "\x1b[38;5;16;48;5;231m"
	qrReset  = "\x1b[0m"
)

// renderQR prints text as a QR code with Unicode half blocks: each character
// cell holds two module rows (upper half = row y, lower half = row y+1), the
// foreground is a dark module and the background a light one.
func renderQR(w io.Writer, text string) error {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return err
	}
	size := code.Size + 2*qrQuietZone
	dark := func(x, y int) bool {
		x, y = x-qrQuietZone, y-qrQuietZone
		return x >= 0 && y >= 0 && x < code.Size && y < code.Size && code.Black(x, y)
	}
	bw := bufio.NewWriter(w)
	for y := 0; y < size; y += 2 {
		bw.WriteString(qrColors)
		for x := 0; x < size; x++ {
			top, bottom := dark(x, y), y+1 < size && dark(x, y+1)
			switch {
			case top && bottom:
				bw.WriteString("█")
			case top:
				bw.WriteString("▀")
			case bottom:
				bw.WriteString("▄")
			default:
				bw.WriteByte(' ')
			}
		}
		bw.WriteString(qrReset + "\n")
	}
	return bw.Flush()
}

// writeQRPNG writes text as a QR code PNG (scale 12 px per module, with the
// quiet zone) so it can be shown on a screen and scanned by a phone camera.
func writeQRPNG(path, text string) error {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return err
	}
	code.Scale = 12
	return os.WriteFile(path, code.PNG(), 0o644)
}
