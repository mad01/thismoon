package reconcile

import (
	"context"
	"errors"
	"fmt"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/tools/t-man/internal/service"
)

// Reconciler implements the reconciliation logic using read-compare-apply pattern
type Reconciler struct {
	manager service.Manager
}

func NewReconciler(manager service.Manager) *Reconciler {
	return &Reconciler{
		manager: manager,
	}
}

type ReconcileResult struct {
	ServiceName string
	Change      *Change
	Applied     bool
	Error       error
}

func (r *ReconcileResult) String() string {
	if r.Error != nil {
		return fmt.Sprintf("%s: error - %v", r.ServiceName, r.Error)
	}
	if r.Applied {
		return fmt.Sprintf("%s: %s (applied)", r.ServiceName, r.Change.Type)
	}
	return fmt.Sprintf("%s: %s (no action needed)", r.ServiceName, r.Change.Type)
}

// Reconcile reconciles a single service using read-compare-apply pattern
// This ensures idempotency by only applying changes when the hash differs
func (r *Reconciler) Reconcile(
	ctx context.Context,
	desired *service.Definition,
) (*ReconcileResult, error) {
	if desired == nil {
		return nil, fmt.Errorf("desired definition cannot be nil")
	}

	if err := desired.Validate(); err != nil {
		return &ReconcileResult{
			ServiceName: desired.Name,
			Error:       fmt.Errorf("validation failed: %w", err),
		}, err
	}

	// READ: Get current state
	current, err := r.manager.Get(ctx, desired.Name)
	if err != nil {
		if !errors.Is(err, service.ErrServiceNotFound) {
			return &ReconcileResult{
				ServiceName: desired.Name,
				Error:       fmt.Errorf("failed to get current state: %w", err),
			}, err
		}
		current = nil
	}

	// COMPARE: Determine what change is needed
	change, err := CompareStates(current, desired)
	if err != nil {
		return &ReconcileResult{
			ServiceName: desired.Name,
			Error:       fmt.Errorf("failed to compare states: %w", err),
		}, err
	}

	result := &ReconcileResult{
		ServiceName: desired.Name,
		Change:      change,
		Applied:     false,
	}

	// APPLY: Take action based on change type
	switch change.Type {
	case ChangeTypeCreate:
		if err := r.manager.Create(ctx, desired); err != nil {
			result.Error = fmt.Errorf("failed to create service: %w", err)
			emitReconcile(
				"error",
				desired.Name,
				"create",
				"service "+desired.Name+" create failed",
				err.Error(),
			)
			return result, err
		}
		result.Applied = true
		emitReconcile(
			"info",
			desired.Name,
			"create",
			"service "+desired.Name+" created",
			change.Reason,
		)

	case ChangeTypeUpdate:
		if err := r.manager.Update(ctx, desired); err != nil {
			result.Error = fmt.Errorf("failed to update service: %w", err)
			emitReconcile(
				"error",
				desired.Name,
				"update",
				"service "+desired.Name+" update failed",
				err.Error(),
			)
			return result, err
		}
		result.Applied = true
		emitReconcile(
			"info",
			desired.Name,
			"update",
			"service "+desired.Name+" updated",
			change.Reason,
		)

	case ChangeTypeDelete:
		if err := r.manager.Delete(ctx, current.Name); err != nil {
			result.Error = fmt.Errorf("failed to delete service: %w", err)
			emitReconcile(
				"error",
				desired.Name,
				"delete",
				"service "+desired.Name+" delete failed",
				err.Error(),
			)
			return result, err
		}
		result.Applied = true
		emitReconcile(
			"info",
			desired.Name,
			"delete",
			"service "+desired.Name+" removed",
			change.Reason,
		)

	case ChangeTypeNone:
		result.Applied = false

	default:
		result.Error = fmt.Errorf("unknown change type: %s", change.Type)
		return result, result.Error
	}

	return result, nil
}

// emitReconcile best-effort records a reconcile action to the local events
// service (events.this). It only fires for applied changes and failures:
// no-op reconciles (ChangeTypeNone) are intentionally silent.
func emitReconcile(level, name, action, title, message string) {
	notify.Emit(notify.Event{
		Source:  "t-man",
		Level:   level,
		Kind:    reconcileKind(action, level),
		Title:   title,
		Message: message,
		Tags:    map[string]string{"service": name, "action": action},
	})
}

// reconcileKinds names each action's event for readers that match on it:
// the applied change first, then its failure.
var reconcileKinds = map[string][2]string{
	"create": {"t-man.service.created", "t-man.service.create-failed"},
	"update": {"t-man.service.updated", "t-man.service.update-failed"},
	"delete": {"t-man.service.removed", "t-man.service.delete-failed"},
}

// reconcileKind returns the kind of an action's event: its failure kind at
// level error, else its applied kind. An action outside reconcileKinds gets
// none, so the event still posts.
func reconcileKind(action, level string) string {
	kinds, ok := reconcileKinds[action]
	if !ok {
		return ""
	}
	if level == "error" {
		return kinds[1]
	}
	return kinds[0]
}

func (r *Reconciler) ReconcileMany(
	ctx context.Context,
	desired []*service.Definition,
) ([]*ReconcileResult, error) {
	results := make([]*ReconcileResult, 0, len(desired))

	for _, def := range desired {
		result, err := r.Reconcile(ctx, def)
		results = append(results, result)

		// Continue processing other services even if one fails
		if err != nil {
			// Error is already captured in result.Error
			continue
		}
	}

	return results, nil
}
