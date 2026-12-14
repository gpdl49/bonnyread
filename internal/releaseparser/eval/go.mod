module github.com/gpdl49/bonnyread/internal/releaseparser/eval

go 1.27.0

require (
	github.com/dlclark/regexp2 v1.11.5
	github.com/gpdl49/bonnyread v0.0.0
	github.com/moistari/rls v0.6.0
)

require (
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/text v0.43.0 // indirect
)

replace github.com/gpdl49/bonnyread => ../../..

replace github.com/moistari/rls => github.com/autobrr/rls v0.8.1
