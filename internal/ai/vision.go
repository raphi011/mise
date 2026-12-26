package ai

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
)

// ErrNoImages: the model can't read images.
var ErrNoImages = errors.New("ai: the model can't read images")

// What servers say when a model takes text only. None has a code for it, and
// each its own words, so these are statements of missing support; an error
// that only mentions images is about something else.
var noImages = regexp.MustCompile(`(?i)` + strings.Join([]string{
	// "does not support image input", "doesn't support the image content"
	`(\bnot|n't|no endpoints found that) (currently )?(support|accept|handle|read|have) ((any|the|using|processing|content of type) )*` + quote + imageInput,
	// "image input is not supported", "image_url is only supported by"
	quote + `(images|(input_)?image_url|image[ _-](input|content|part)s?|(input_)?image\b['"` + "`" + `]|vision|multi-?modal( \w+)?)` + quote + ` ((is|are) )?(not|only|un)( currently| yet)? ?(supported|enabled|available|accepted)`,
	// "unknown variant `image_url`", "Invalid value: 'image_url'"
	`(unknown variant|invalid (value|type|content type)|unsupported (value|content type)):? ['"` + "`" + `](input_)?image(_url)?['"` + "`" + `]`,
	`not an? (multi-?modal|vision)`,
	`\b(no|without|lacks) (vision|image) (support|capabilit|input)`,
	`only (supports?|accepts?) text`,
	`text-only model`,
	`content must be a string`,
	`at most 0 image`,
	`missing data required for image input`,
}, "|"))

const (
	quote      = "['\"`]?"
	imageInput = `(image|vision|multi-?modal)`
)

// oneImage matches complaints about an image by a model that reads them,
// and about making some.
var oneImage = regexp.MustCompile(`(?i)too (large|big|many|small)|larger than|exceed|at most [1-9]|dimension|resolution|corrupt|base64|\bformats?\b|(image|file|media|mime)[ _]types?\b|image (generation|editing|output)`)

// NoImages reports whether err, from a request with images, says that the
// model can't read them. Some servers drop images without an error.
func NoImages(err error) bool {
	var pe *ProviderError
	if !errors.As(err, &pe) {
		return false
	}
	switch pe.Status {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity,
		http.StatusInternalServerError, http.StatusNotImplemented:
		msg := pe.Message
		if pe.Model != "" {
			// Only as a whole: "m" is in "image" too.
			name := regexp.MustCompile(`(?i)(^|\W)` + regexp.QuoteMeta(pe.Model) + `(\W|$)`)
			msg = name.ReplaceAllString(msg, "${1}model${2}")
		}
		return noImages.MatchString(msg) && !oneImage.MatchString(msg)
	}
	return false
}
