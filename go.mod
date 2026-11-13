module git.drblez.ru/drblez/uniedit

go 1.27.3

require (
	github.com/antchfx/xpath v1.3.9
	github.com/arnodel/golua v0.4.0
	golang.org/x/sys v0.49.0
	golang.org/x/text v0.43.0
)

require (
	github.com/BurntSushi/toml v1.4.1-0.20240526193622-a339e1f7089c // indirect
	golang.org/x/exp/typeparams v0.0.0-20231108232855-2478ac86f678 // indirect
	golang.org/x/mod v0.41.0 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/tools v0.51.0 // indirect
	honnef.co/go/tools v0.8.2 // indirect
)

tool honnef.co/go/tools/cmd/staticcheck

replace github.com/antchfx/xpath => ./third_party/xpath

// Локальное расширение квоты времени для coroutine API без смены memory context.
replace github.com/arnodel/golua => ./third_party/golua
