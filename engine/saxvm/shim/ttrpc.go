package shim

import (
	"context"

	taskAPI "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/ttrpc"
)

// Task service names: containerd 1.x speaks v2, 2.x v3. Their messages are
// the same on the wire, so one implementation serves both.
const (
	taskV2 = "containerd.task.v2.Task"
	taskV3 = "containerd.task.v3.Task"
)

func method[R, S any](fn func(context.Context, *R) (S, error)) ttrpc.Method {
	return func(ctx context.Context, unmarshal func(any) error) (any, error) {
		var req R
		if err := unmarshal(&req); err != nil {
			return nil, err
		}
		return fn(ctx, &req)
	}
}

// registerTask serves s under both task service names.
func registerTask(srv *ttrpc.Server, s taskAPI.TTRPCTaskService) {
	for _, name := range []string{taskV2, taskV3} {
		srv.RegisterService(name, &ttrpc.ServiceDesc{Methods: map[string]ttrpc.Method{
			"State": method(s.State), "Create": method(s.Create), "Start": method(s.Start),
			"Delete": method(s.Delete), "Pids": method(s.Pids), "Pause": method(s.Pause),
			"Resume": method(s.Resume), "Checkpoint": method(s.Checkpoint), "Kill": method(s.Kill),
			"Exec": method(s.Exec), "ResizePty": method(s.ResizePty), "CloseIO": method(s.CloseIO),
			"Update": method(s.Update), "Wait": method(s.Wait), "Stats": method(s.Stats),
			"Connect": method(s.Connect), "Shutdown": method(s.Shutdown),
		}})
	}
}
