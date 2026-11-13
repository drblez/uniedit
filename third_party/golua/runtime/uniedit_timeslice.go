//go:build !noquotas

package runtime

// ResetTimeSlice начинает новый вычислительный участок при остановленной Lua VM.
// Вызывающий host обязан приостановить все coroutine и последовательно владеть
// Runtime. Метод не меняет память, флаги безопасности, лимиты или статус.
// CPU ticks и elapsed time считаются заново для следующего участка.
// Он исключает I/O host из Millis и сохраняет общий memory context для frames,
// которые были выделены до yield и будут освобождены после следующего resume.
// Параметров/результатов нет; Lua API этот метод не предоставляет.
func (r *Runtime) ResetTimeSlice() {
	r.startTime = now()
	r.usedResources.Millis = 0
	r.usedResources.Cpu = 0
	r.nextCpuThreshold = 0
}
