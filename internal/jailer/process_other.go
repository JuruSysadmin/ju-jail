//go:build !linux

package jailer

import "context"

func Start(context.Context, Config) (*Process, error) { return nil, ErrUnsupported }
func (p *Process) Stop(context.Context) (Exit, error) { return Exit{}, ErrUnsupported }
