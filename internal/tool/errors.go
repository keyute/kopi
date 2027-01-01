package tool

import (
	"errors"
	"fmt"
)

var (
	ErrEditConflict       = errors.New("file changed during edit")
	ErrTargetChanged      = errors.New("workspace traversal changed")
	ErrOutsideWorkspace   = errors.New("path is outside the workspace")
	ErrInWorkspace        = errors.New("directory is already in the workspace")
	ErrProtected          = errors.New("path is protected")
	ErrBinary             = errors.New("file is binary")
	ErrIsDirectory        = errors.New("path is a directory")
	ErrNotDirectory       = errors.New("path is not a directory")
	ErrNotRegular         = errors.New("path is not a regular file")
	ErrInvalidArgs        = errors.New("invalid arguments")
	ErrTooLarge           = errors.New("file is too large")
	ErrNoMatch            = errors.New("old_string was not found")
	ErrAmbiguousMatch     = errors.New("old_string matches more than once")
	ErrExitStatus         = errors.New("command failed")
	ErrStopped            = errors.New("command stopped")
	ErrCommandTimeout     = errors.New("command stopped at its timeout")
	ErrUnknownTask        = errors.New("unknown task")
	ErrUnknownSkill       = errors.New("unknown skill")
	ErrUnknownAgent       = errors.New("unknown subagent type")
	ErrSkillChanged       = errors.New("skill directory changed since Kopi started")
	ErrURLNotAllowed      = errors.New("URL is not allowed")
	ErrHTTPStatus         = errors.New("server returned an error status")
	ErrUnsupportedContent = errors.New("unsupported content type")
	ErrPageTooLarge       = errors.New("page is too large")
	ErrEmptyPage          = errors.New("page has no text")
	ErrTooManyRedirects   = errors.New("too many redirects")
	ErrNotPlanMode        = errors.New("the session is not in plan mode")
	ErrNoPlan             = errors.New("the plan file is missing or empty")
)

var errStoppedByOwner = fmt.Errorf("%w by its owner", ErrStopped)
