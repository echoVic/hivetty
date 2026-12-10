package main

import "github.com/egoist/mygo/ui"

// UI transactions keep the persisted model and the controls that edit it in
// sync. Structural readers derive their own keys from the model revision.
func (a *app) ensureSignals() {
	if a.uiRevision != nil {
		return
	}
	a.uiRevision = ui.NewSignal(uint64(0))
	a.uiLocale = ui.NewSignal(currentLang())
	a.widgetBindings = make(map[any]widgetBinding)
	a.paletteScroll = ui.NewScrollState()
}

type widgetBinding interface {
	pull()
	push()
}

type fieldBinding[T comparable] struct {
	model *T
	value *ui.Signal[T]
	last  T
}

func (b *fieldBinding[T]) pull() {
	if value := b.value.Peek(); value != b.last && *b.model == b.last {
		*b.model = value
		b.last = value
	}
}

func (b *fieldBinding[T]) push() {
	b.last = *b.model
	b.value.Set(b.last)
}

func binding[T comparable](a *app, field *T) *ui.Signal[T] {
	a.ensureSignals()
	if b, ok := a.widgetBindings[field]; ok {
		return b.(*fieldBinding[T]).value
	}
	b := &fieldBinding[T]{model: field, value: ui.NewSignal(*field), last: *field}
	a.widgetBindings[field] = b
	return b.value
}

func (a *app) observe() {
	a.ensureSignals()
	a.uiRevision.Get()
}

func (a *app) publish() {
	a.ensureSignals()
	a.leftSize = clampSidebarWidth(a.leftSize)
	for _, b := range a.widgetBindings {
		// A direct publication, such as an appearance change, can arrive
		// while a control holds a draft that has not reached the model yet.
		b.pull()
		b.push()
	}
	a.uiRevision.Set(a.uiRevision.Peek() + 1)
}

func onUI(a *app, fn func()) func() {
	return func() {
		for _, b := range a.widgetBindings {
			b.pull()
		}
		fn()
		a.publish()
	}
}

// Escape and outside clicks can close overlays without calling an app action.
func (a *app) trackOverlay(field *bool, afterClose func()) {
	open := binding(a, field)
	model := a.widgetBindings[field]
	ui.Watch(open.Get, func(value, previous bool) {
		before := *field
		model.pull()
		closed := previous && !value && afterClose != nil
		if closed {
			afterClose()
		}
		if (*field != before || closed) && a.uiCtx != nil {
			a.uiCtx.Post(a.publish)
		}
	})
}
