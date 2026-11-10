package search

import (
	"context"
	"crypto/sha256"
	"math"
	"regexp/syntax"
	"unicode/utf8"
)

// RegexpPlan описывает верхнюю оценку RAM до компиляции/сопоставления.
// Оценки включают служебные структуры stdlib, но не входной текст и IPC.
type RegexpPlan struct {
	// PatternSHA256 связывает план с исходным UTF-8 образцом.
	PatternSHA256 [32]byte
	// Groups включает основное совпадение (группу 0).
	Groups uint64
	// ParseBytes и ProgramBytes резервируются одновременно при компиляции.
	ParseBytes, ProgramBytes uint64
}

// RegexpParseBytes рассчитывает допуск разбора без самого разбора образца.
// patternBytes — размер UTF-8 образца; insensitive добавляет обёртку (?i:).
// Возвращает число байтов либо ErrResource при переполнении.
func RegexpParseBytes(patternBytes uint64, insensitive bool) (uint64, error) {
	if insensitive {
		if patternBytes > math.MaxUint64-5 {
			return 0, ErrResource
		}
		patternBytes += 5
	}
	if patternBytes > (math.MaxUint64-4096)/1024 {
		return 0, ErrResource
	}
	return patternBytes*1024 + 4096, nil
}

// PlanRegexp проверяет синтаксис request и оценивает программу без компиляции.
// ctx управляет отменой, admit допускает дерево до аллокаций. Возвращает план либо
// ошибку синтаксиса/ресурса. Вызывается внутри изолированного ComputeGate:
// syntax.Parse не поддерживает прерывание посреди разбора.
func PlanRegexp(ctx context.Context, request SearchRequest, admit Admission) (RegexpPlan, error) {
	_, plan, release, err := parseRegexp(ctx, request, admit)
	if release != nil {
		release()
	}
	return plan, err
}

// parseRegexp удерживает дерево и его резерв до release; текст ошибки stdlib
// с образцом не выходит за границу matcher.
func parseRegexp(ctx context.Context, request SearchRequest, admit Admission) (string, RegexpPlan, func(), error) {
	if ctx == nil || admit == nil || !request.Regexp || !utf8.ValidString(request.Pattern) || request.RegexpCallBudget < 0 {
		return "", RegexpPlan{}, nil, ErrInvalid
	}
	parseBytes, err := RegexpParseBytes(uint64(len(request.Pattern)), !request.CaseSensitive)
	if err != nil {
		return "", RegexpPlan{}, nil, err
	}
	release, err := admit(ctx, parseBytes)
	if err != nil || release == nil {
		if err == nil {
			err = ErrInvalid
		}
		return "", RegexpPlan{}, nil, err
	}
	fail := func(err error) (string, RegexpPlan, func(), error) {
		release()
		return "", RegexpPlan{}, nil, err
	}
	if err = ctx.Err(); err != nil {
		return fail(err)
	}
	pattern := request.Pattern
	if !request.CaseSensitive {
		pattern = "(?i:" + pattern + ")"
	}
	tree, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return fail(ErrInvalid)
	}
	units, err := regexpUnits(tree)
	if err != nil || units > (math.MaxUint64-uint64(len(pattern))*1024-65536)/1024 {
		return fail(ErrResource)
	}
	if err = ctx.Err(); err != nil {
		return fail(err)
	}
	return pattern, RegexpPlan{PatternSHA256: sha256.Sum256([]byte(request.Pattern)), Groups: uint64(tree.MaxCap()) + 1, ParseBytes: parseBytes, ProgramBytes: units*1024 + uint64(len(pattern))*1024 + 65536}, release, nil
}
