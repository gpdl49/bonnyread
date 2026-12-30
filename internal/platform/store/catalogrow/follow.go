package catalogrow

import "errors"

var ErrTVFollowConflict = errors.New("existing follow has a different policy")
