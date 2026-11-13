//go:build noquotas

package runtime

// ResetTimeSlice не имеет эффекта в upstream noquotas-конфигурации.
// UniEdit запрещает запуск скриптов при QuotasAvailable=false.
func (r *Runtime) ResetTimeSlice() {}
