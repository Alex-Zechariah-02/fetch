// A rider's board: the positions in orders.list of the jobs waiting for a
// rider and of the orders each rider carries, so jobs and carried read only
// those positions instead of walking every order.

package services

import "slices"

// board holds orders.list positions in ascending order: a waiting order is
// ready with no rider, a carried one is picked up and has that rider.
type board struct {
	waiting []int
	carried map[string][]int
}

// add puts position where order belongs on the board, or nowhere.
func (b *board) add(position int, order *Order) {
	if order.Status == orderReady && order.Rider == nil {
		at, _ := slices.BinarySearch(b.waiting, position)
		b.waiting = slices.Insert(b.waiting, at, position)
		return
	}
	if order.Status != orderPicked || order.Rider == nil {
		return
	}
	rider := *order.Rider
	at, _ := slices.BinarySearch(b.carried[rider], position)
	b.carried[rider] = slices.Insert(b.carried[rider], at, position)
}

// drop takes position out of where order belongs: a hand-edited order can
// leave its position somewhere else or nowhere, so a miss removes nothing.
func (b *board) drop(position int, order *Order) {
	if order.Status == orderReady && order.Rider == nil {
		if at, found := slices.BinarySearch(b.waiting, position); found {
			b.waiting = slices.Delete(b.waiting, at, at+1)
		}
		return
	}
	if order.Status != orderPicked || order.Rider == nil {
		return
	}
	rider := *order.Rider
	list := b.carried[rider]
	if at, found := slices.BinarySearch(list, position); found {
		list = slices.Delete(list, at, at+1)
	}
	if len(list) == 0 {
		delete(b.carried, rider)
		return
	}
	b.carried[rider] = list
}
