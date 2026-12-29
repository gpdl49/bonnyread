package dotnetregex

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ErrUnknownBlock reports a .NET named block that the table does not define.
var ErrUnknownBlock = errors.New("unknown .NET named block")

// Normalize rewrites .NET named Unicode blocks (\p{IsX} and \P{IsX}) to
// code-point ranges and leaves every other part of the pattern unchanged
// (PRF-098). Inside a character class the range is spliced in; outside one
// it is wrapped in [...] or [^...].
//
// The rewrite matches internal/domain/releaseparser/arr/movie's normaliser, which
// predates this package and should move onto it.
func Normalize(pattern string) (string, error) {
	var result strings.Builder
	classDepth := 0
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '[':
			if classDepth == 0 || (i > 0 && pattern[i-1] == '-') {
				classDepth++
			}
		case ']':
			if classDepth > 0 && pattern[i-1] != '[' && !(pattern[i-1] == '^' && i > 1 && pattern[i-2] == '[') {
				classDepth--
			}
		case '\\':
			if i+1 == len(pattern) {
				break
			}
			if !strings.HasPrefix(pattern[i:], `\p{Is`) && !strings.HasPrefix(pattern[i:], `\P{Is`) {
				result.WriteString(pattern[i : i+2])
				i += 2
				continue
			}
			end := strings.IndexByte(pattern[i+3:], '}')
			if end < 0 {
				return "", fmt.Errorf("%w: unterminated escape", ErrUnknownBlock)
			}
			end += i + 3
			name := pattern[i+3 : end]
			block, ok := dotNetBlocks[name]
			if !ok {
				return "", fmt.Errorf("%w: %s", ErrUnknownBlock, name)
			}
			negated := pattern[i+1] == 'P'
			if classDepth == 0 {
				result.WriteByte('[')
				if negated {
					result.WriteByte('^')
				}
				writeRange(&result, block.first, block.last)
				result.WriteByte(']')
			} else if negated {
				if block.first > 0 {
					writeRange(&result, 0, block.first-1)
				}
				if block.last < utf8.MaxRune {
					writeRange(&result, block.last+1, utf8.MaxRune)
				}
			} else {
				writeRange(&result, block.first, block.last)
			}
			i = end + 1
			continue
		}
		result.WriteByte(pattern[i])
		i++
	}
	return result.String(), nil
}

func writeRange(output *strings.Builder, first, last rune) {
	fmt.Fprintf(output, `\x{%X}-\x{%X}`, first, last)
}

// Named block ranges documented by .NET. The bounds are inclusive.
// https://learn.microsoft.com/en-us/dotnet/standard/base-types/character-classes-in-regular-expressions#supported-named-blocks
var dotNetBlocks = map[string]struct{ first, last rune }{
	"IsAlphabeticPresentationForms":         {0xFB00, 0xFB4F},
	"IsArabic":                              {0x0600, 0x06FF},
	"IsArabicPresentationForms-A":           {0xFB50, 0xFDFF},
	"IsArabicPresentationForms-B":           {0xFE70, 0xFEFF},
	"IsArmenian":                            {0x0530, 0x058F},
	"IsArrows":                              {0x2190, 0x21FF},
	"IsBasicLatin":                          {0x0000, 0x007F},
	"IsBengali":                             {0x0980, 0x09FF},
	"IsBlockElements":                       {0x2580, 0x259F},
	"IsBopomofo":                            {0x3100, 0x312F},
	"IsBopomofoExtended":                    {0x31A0, 0x31BF},
	"IsBoxDrawing":                          {0x2500, 0x257F},
	"IsBraillePatterns":                     {0x2800, 0x28FF},
	"IsBuhid":                               {0x1740, 0x175F},
	"IsCJKCompatibility":                    {0x3300, 0x33FF},
	"IsCJKCompatibilityForms":               {0xFE30, 0xFE4F},
	"IsCJKCompatibilityIdeographs":          {0xF900, 0xFAFF},
	"IsCJKRadicalsSupplement":               {0x2E80, 0x2EFF},
	"IsCJKSymbolsandPunctuation":            {0x3000, 0x303F},
	"IsCJKUnifiedIdeographs":                {0x4E00, 0x9FFF},
	"IsCJKUnifiedIdeographsExtensionA":      {0x3400, 0x4DBF},
	"IsCherokee":                            {0x13A0, 0x13FF},
	"IsCombiningDiacriticalMarks":           {0x0300, 0x036F},
	"IsCombiningDiacriticalMarksforSymbols": {0x20D0, 0x20FF},
	"IsCombiningHalfMarks":                  {0xFE20, 0xFE2F},
	"IsCombiningMarksforSymbols":            {0x20D0, 0x20FF},
	"IsControlPictures":                     {0x2400, 0x243F},
	"IsCurrencySymbols":                     {0x20A0, 0x20CF},
	"IsCyrillic":                            {0x0400, 0x04FF},
	"IsCyrillicSupplement":                  {0x0500, 0x052F},
	"IsDevanagari":                          {0x0900, 0x097F},
	"IsDingbats":                            {0x2700, 0x27BF},
	"IsEnclosedAlphanumerics":               {0x2460, 0x24FF},
	"IsEnclosedCJKLettersandMonths":         {0x3200, 0x32FF},
	"IsEthiopic":                            {0x1200, 0x137F},
	"IsGeneralPunctuation":                  {0x2000, 0x206F},
	"IsGeometricShapes":                     {0x25A0, 0x25FF},
	"IsGeorgian":                            {0x10A0, 0x10FF},
	"IsGreek":                               {0x0370, 0x03FF},
	"IsGreekExtended":                       {0x1F00, 0x1FFF},
	"IsGreekandCoptic":                      {0x0370, 0x03FF},
	"IsGujarati":                            {0x0A80, 0x0AFF},
	"IsGurmukhi":                            {0x0A00, 0x0A7F},
	"IsHalfwidthandFullwidthForms":          {0xFF00, 0xFFEF},
	"IsHangulCompatibilityJamo":             {0x3130, 0x318F},
	"IsHangulJamo":                          {0x1100, 0x11FF},
	"IsHangulSyllables":                     {0xAC00, 0xD7AF},
	"IsHanunoo":                             {0x1720, 0x173F},
	"IsHebrew":                              {0x0590, 0x05FF},
	"IsHighPrivateUseSurrogates":            {0xDB80, 0xDBFF},
	"IsHighSurrogates":                      {0xD800, 0xDB7F},
	"IsHiragana":                            {0x3040, 0x309F},
	"IsIPAExtensions":                       {0x0250, 0x02AF},
	"IsIdeographicDescriptionCharacters":    {0x2FF0, 0x2FFF},
	"IsKanbun":                              {0x3190, 0x319F},
	"IsKangxiRadicals":                      {0x2F00, 0x2FDF},
	"IsKannada":                             {0x0C80, 0x0CFF},
	"IsKatakana":                            {0x30A0, 0x30FF},
	"IsKatakanaPhoneticExtensions":          {0x31F0, 0x31FF},
	"IsKhmer":                               {0x1780, 0x17FF},
	"IsKhmerSymbols":                        {0x19E0, 0x19FF},
	"IsLao":                                 {0x0E80, 0x0EFF},
	"IsLatin-1Supplement":                   {0x0080, 0x00FF},
	"IsLatinExtended-A":                     {0x0100, 0x017F},
	"IsLatinExtended-B":                     {0x0180, 0x024F},
	"IsLatinExtendedAdditional":             {0x1E00, 0x1EFF},
	"IsLetterlikeSymbols":                   {0x2100, 0x214F},
	"IsLimbu":                               {0x1900, 0x194F},
	"IsLowSurrogates":                       {0xDC00, 0xDFFF},
	"IsMalayalam":                           {0x0D00, 0x0D7F},
	"IsMathematicalOperators":               {0x2200, 0x22FF},
	"IsMiscellaneousMathematicalSymbols-A":  {0x27C0, 0x27EF},
	"IsMiscellaneousMathematicalSymbols-B":  {0x2980, 0x29FF},
	"IsMiscellaneousSymbols":                {0x2600, 0x26FF},
	"IsMiscellaneousSymbolsandArrows":       {0x2B00, 0x2BFF},
	"IsMiscellaneousTechnical":              {0x2300, 0x23FF},
	"IsMongolian":                           {0x1800, 0x18AF},
	"IsMyanmar":                             {0x1000, 0x109F},
	"IsNumberForms":                         {0x2150, 0x218F},
	"IsOgham":                               {0x1680, 0x169F},
	"IsOpticalCharacterRecognition":         {0x2440, 0x245F},
	"IsOriya":                               {0x0B00, 0x0B7F},
	"IsPhoneticExtensions":                  {0x1D00, 0x1D7F},
	"IsPrivateUse":                          {0xE000, 0xF8FF},
	"IsPrivateUseArea":                      {0xE000, 0xF8FF},
	"IsRunic":                               {0x16A0, 0x16FF},
	"IsSinhala":                             {0x0D80, 0x0DFF},
	"IsSmallFormVariants":                   {0xFE50, 0xFE6F},
	"IsSpacingModifierLetters":              {0x02B0, 0x02FF},
	"IsSpecials":                            {0xFFF0, 0xFFFF},
	"IsSuperscriptsandSubscripts":           {0x2070, 0x209F},
	"IsSupplementalArrows-A":                {0x27F0, 0x27FF},
	"IsSupplementalArrows-B":                {0x2900, 0x297F},
	"IsSupplementalMathematicalOperators":   {0x2A00, 0x2AFF},
	"IsSyriac":                              {0x0700, 0x074F},
	"IsTagalog":                             {0x1700, 0x171F},
	"IsTagbanwa":                            {0x1760, 0x177F},
	"IsTaiLe":                               {0x1950, 0x197F},
	"IsTamil":                               {0x0B80, 0x0BFF},
	"IsTelugu":                              {0x0C00, 0x0C7F},
	"IsThaana":                              {0x0780, 0x07BF},
	"IsThai":                                {0x0E00, 0x0E7F},
	"IsTibetan":                             {0x0F00, 0x0FFF},
	"IsUnifiedCanadianAboriginalSyllabics":  {0x1400, 0x167F},
	"IsVariationSelectors":                  {0xFE00, 0xFE0F},
	"IsYiRadicals":                          {0xA490, 0xA4CF},
	"IsYiSyllables":                         {0xA000, 0xA48F},
	"IsYijingHexagramSymbols":               {0x4DC0, 0x4DFF},
}
