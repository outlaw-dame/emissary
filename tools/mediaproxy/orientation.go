package mediaproxy

import (
	"encoding/binary"
	"image"
	"image/color"
)

// jpegOrientation reads the EXIF orientation (1 to 8) from a JPEG file.  It returns 1, meaning "draw
// as stored", for anything it cannot read or does not trust: a file that is not a JPEG, has no EXIF
// block, or has a damaged one.  Every read is bounds-checked and nothing is allocated from a size
// found in the file.
func jpegOrientation(data []byte) int {

	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}

	position := 2

	// Walk the segments that come before the image data.  EXIF lives in an APP1 segment near the start.
	for position+4 <= len(data) {

		if data[position] != 0xFF {
			return 1
		}

		marker := data[position+1]

		switch {
		case marker == 0xFF: // Padding byte before a marker
			position++
			continue
		case marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7): // Markers with no length
			position += 2
			continue
		case marker == 0xDA || marker == 0xD9: // Image data or end of file: no EXIF after this point
			return 1
		}

		length := int(binary.BigEndian.Uint16(data[position+2:]))

		if length < 2 || position+2+length > len(data) {
			return 1
		}

		if marker == 0xE1 {
			if value := exifOrientation(data[position+4 : position+2+length]); value != 0 {
				return value
			}
		}

		position += 2 + length
	}

	return 1
}

// exifOrientation reads the orientation tag from the body of an APP1 segment.  It returns 0 if the
// segment is not EXIF or has no valid orientation.
func exifOrientation(segment []byte) int {

	const header = "Exif\x00\x00"

	if len(segment) < len(header)+8 || string(segment[:len(header)]) != header {
		return 0
	}

	tiff := segment[len(header):]

	var order binary.ByteOrder

	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0
	}

	if order.Uint16(tiff[2:]) != 42 {
		return 0
	}

	offset := int(order.Uint32(tiff[4:]))

	if offset < 8 || offset > len(tiff)-2 {
		return 0
	}

	count := int(order.Uint16(tiff[offset:]))
	entries := tiff[offset+2:]

	// Each entry is 12 bytes: tag, type, count, value.  The count comes from the file, so it is capped by what is there.
	for index := 0; index < count && (index+1)*12 <= len(entries); index++ {

		entry := entries[index*12 : (index+1)*12]

		if order.Uint16(entry) != 0x0112 {
			continue
		}

		// The value is one SHORT (type 3) stored in the first two bytes of the value field
		if order.Uint16(entry[2:]) != 3 || order.Uint32(entry[4:]) != 1 {
			return 0
		}

		value := int(order.Uint16(entry[8:]))

		if value < 1 || value > 8 {
			return 0
		}

		return value
	}

	return 0
}

// orient redraws a picture upright, given its EXIF orientation.  Orientation 1 (and anything out of
// range) returns the picture as it is.
func orient(source image.Image, orientation int) image.Image {

	if orientation < 2 || orientation > 8 {
		return source
	}

	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()

	// Orientations 5 to 8 turn the picture a quarter turn, which swaps its sides
	targetWidth, targetHeight := width, height

	if orientation >= 5 {
		targetWidth, targetHeight = height, width
	}

	target := image.NewNRGBA(image.Rect(0, 0, targetWidth, targetHeight))

	for y := range targetHeight {
		for x := range targetWidth {

			var sourceX, sourceY int

			switch orientation {
			case 2: // Mirrored left to right
				sourceX, sourceY = width-1-x, y
			case 3: // Turned half way
				sourceX, sourceY = width-1-x, height-1-y
			case 4: // Mirrored top to bottom
				sourceX, sourceY = x, height-1-y
			case 5: // Mirrored along the main diagonal
				sourceX, sourceY = y, x
			case 6: // Turned a quarter clockwise
				sourceX, sourceY = y, height-1-x
			case 7: // Mirrored along the other diagonal
				sourceX, sourceY = width-1-y, height-1-x
			case 8: // Turned a quarter counter-clockwise
				sourceX, sourceY = width-1-y, x
			}

			target.Set(x, y, color.NRGBAModel.Convert(source.At(bounds.Min.X+sourceX, bounds.Min.Y+sourceY)))
		}
	}

	return target
}
