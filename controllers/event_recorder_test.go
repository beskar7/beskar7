/*
Copyright 2024 The Beskar7 Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"fmt"
	"sync"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// recordedEvent is one event a captureRecorder saw.
type recordedEvent struct {
	// Regarding and Related are the objects the event is about, as <type>/<name>.
	Regarding string
	Related   string
	EventType string
	Reason    string
	Action    string
	Note      string
}

// captureRecorder keeps every event with its action, which events.FakeRecorder drops.
type captureRecorder struct {
	mu     sync.Mutex
	events []recordedEvent
}

func (c *captureRecorder) Eventf(regarding runtime.Object, related runtime.Object, eventtype, reason, action, note string,
	args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, recordedEvent{
		Regarding: eventObject(regarding),
		Related:   eventObject(related),
		EventType: eventtype,
		Reason:    reason,
		Action:    action,
		Note:      fmt.Sprintf(note, args...),
	})
}

func eventObject(obj runtime.Object) string {
	if o, ok := obj.(client.Object); ok {
		return fmt.Sprintf("%T/%s", o, o.GetName())
	}
	return ""
}

// withReason returns the recorded events with the given reason.
func (c *captureRecorder) withReason(reason string) []recordedEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	var matched []recordedEvent
	for _, e := range c.events {
		if e.Reason == reason {
			matched = append(matched, e)
		}
	}
	return matched
}
