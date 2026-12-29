package app

import "errors"

// pluginParseRelease implements the parse_release wire selection.
func (app *App) pluginParseRelease(kind, title string) (any, error) {
	switch kind {
	case "tv", "":
		release, err := app.releaseParser.ParseTV(title)
		if err != nil {
			return nil, err
		}
		return release, nil
	case "movie":
		release, err := app.releaseParser.ParseMovie(title)
		if err != nil {
			return nil, err
		}
		return release, nil
	default:
		return nil, errors.New("kind must be tv or movie")
	}
}
