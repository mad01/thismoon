package reconcile

import (
	"fmt"

	"github.com/mad01/thismoon/tools/t-man/internal/service"
)

type ChangeType string

const (
	ChangeTypeNone   ChangeType = "none"
	ChangeTypeCreate ChangeType = "create"
	ChangeTypeUpdate ChangeType = "update"
	ChangeTypeDelete ChangeType = "delete"
)

type Change struct {
	Type        ChangeType
	ServiceName string
	Reason      string
	Current     *service.Definition
	Desired     *service.Definition
}

func (c *Change) String() string {
	switch c.Type {
	case ChangeTypeCreate:
		return fmt.Sprintf("Create service '%s': %s", c.ServiceName, c.Reason)
	case ChangeTypeUpdate:
		return fmt.Sprintf("Update service '%s': %s", c.ServiceName, c.Reason)
	case ChangeTypeDelete:
		return fmt.Sprintf("Delete service '%s': %s", c.ServiceName, c.Reason)
	case ChangeTypeNone:
		return fmt.Sprintf("No change for service '%s'", c.ServiceName)
	default:
		return fmt.Sprintf("Unknown change type for service '%s'", c.ServiceName)
	}
}

// CompareStates compares current and desired service definitions
// Returns a Change describing what action is needed
func CompareStates(current, desired *service.Definition) (*Change, error) {
	if desired != nil && current == nil {
		return &Change{
			Type:        ChangeTypeCreate,
			ServiceName: desired.Name,
			Reason:      "service does not exist",
			Desired:     desired,
		}, nil
	}

	if current != nil && desired == nil {
		return &Change{
			Type:        ChangeTypeDelete,
			ServiceName: current.Name,
			Reason:      "service no longer in desired state",
			Current:     current,
		}, nil
	}

	if current == nil && desired == nil {
		return &Change{
			Type:   ChangeTypeNone,
			Reason: "both current and desired are nil",
		}, nil
	}

	currentHash, err := current.Hash()
	if err != nil {
		return nil, fmt.Errorf("failed to compute current hash: %w", err)
	}

	desiredHash, err := desired.Hash()
	if err != nil {
		return nil, fmt.Errorf("failed to compute desired hash: %w", err)
	}

	if currentHash != desiredHash {
		return &Change{
			Type:        ChangeTypeUpdate,
			ServiceName: desired.Name,
			Reason: fmt.Sprintf(
				"configuration changed (hash: %s -> %s)",
				currentHash[:8],
				desiredHash[:8],
			),
			Current: current,
			Desired: desired,
		}, nil
	}

	return &Change{
		Type:        ChangeTypeNone,
		ServiceName: desired.Name,
		Reason:      "configuration unchanged",
		Current:     current,
		Desired:     desired,
	}, nil
}
