package gantry

import (
	"context"
	"log/slog"
	"reflect"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
)

type scaleWatch struct {
	apps    map[string]string
	targets cache.SharedInformer
	slots   cache.SharedInformer
	writers cache.SharedIndexInformer
}

type watchSource[L runtime.Object] interface {
	List(context.Context, metav1.ListOptions) (L, error)
	Watch(context.Context, metav1.ListOptions) (watch.Interface, error)
}

func namespaceWatch[L runtime.Object](resource watchSource[L], selector string) *cache.ListWatch {
	return &cache.ListWatch{
		ListWithContextFunc: func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
			limited, stop := context.WithTimeout(ctx, 30*time.Second)
			defer stop()
			opts.LabelSelector = selector
			return resource.List(limited, opts)
		},
		WatchFuncWithContext: func(ctx context.Context, opts metav1.ListOptions) (watch.Interface, error) {
			opts.LabelSelector = selector
			return resource.Watch(ctx, opts)
		},
	}
}

// Index both the supported logical target and competing slot writers.
// HPAs need not carry Gantry's labels, so never filter this watch by label.
func writerTargets(obj any) ([]string, error) {
	if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = tombstone.Obj
	}
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		return nil, nil
	}
	ref := fieldLabels(u, "spec", "scaleTargetRef")
	kind, name := ref["kind"], ref["name"]
	if strings.EqualFold(kind, "RolloutScale") {
		return []string{name}, nil
	}
	if strings.EqualFold(kind, "Deployment") {
		for _, suffix := range []string{"-blue", "-green"} {
			if base, ok := strings.CutSuffix(name, suffix); ok {
				return []string{base}, nil
			}
		}
	}
	return nil, nil
}

func (a *agent) scaleSources(client dynamic.Interface, changes metadata.Interface) map[string]*scaleWatch {
	sources := map[string]*scaleWatch{}
	for app, b := range a.config.Applications {
		if b.ScaleTarget == "" {
			continue
		}
		ns := b.Namespace
		if sources[ns] == nil {
			selector := labels.Set{clusterKey: a.config.Cluster}.String()
			targets := namespaceWatch(client.Resource(scaleGVR).Namespace(ns), selector)
			// Read just the metadata on this stream. A fresh GET of the pinned
			// slot supplies the actual workload and availability during reconciliation.
			slots := namespaceWatch(changes.Resource(supported["apps/v1/Deployment"]).Namespace(ns), selector+","+slotKey+" in (blue,green)")
			writers := namespaceWatch(client.Resource(supported["autoscaling/v2/HorizontalPodAutoscaler"]).Namespace(ns), "")
			sources[ns] = &scaleWatch{
				apps:    map[string]string{},
				slots:   cache.NewSharedInformer(slots, &metav1.PartialObjectMetadata{}, 0),
				targets: cache.NewSharedInformer(targets, &unstructured.Unstructured{}, 0),
				writers: cache.NewSharedIndexInformer(writers, &unstructured.Unstructured{}, 0, cache.Indexers{"target": writerTargets}),
			}
		}
		sources[ns].apps[b.ScaleTarget] = app
	}
	return sources
}

// Watch once per namespace and resource, independent of application count.
// Both replicas take part. Events are only hints and writes always use fresh
// reads and resource versions. HPA status churn cannot trigger scale writes.
func (a *agent) runScaleWatches(ctx context.Context) {
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())
	var group errgroup.Group
	for ns, w := range a.watches {
		add := func(obj any) {
			u := obj.(*unstructured.Unstructured)
			if app := w.apps[u.GetName()]; app != "" {
				q.Add(app)
			}
		}
		_, err := w.targets.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc: add, UpdateFunc: func(oldObj, newObj any) {
				old, u := oldObj.(*unstructured.Unstructured), newObj.(*unstructured.Unstructured)
				before, _, _ := unstructured.NestedFieldNoCopy(old.Object, "status", "plan")
				after, _, _ := unstructured.NestedFieldNoCopy(u.Object, "status", "plan")
				if old.GetUID() != u.GetUID() || old.GetGeneration() != u.GetGeneration() || !reflect.DeepEqual(before, after) || !reflect.DeepEqual(old.GetLabels(), u.GetLabels()) {
					add(u)
				}
			},
		})
		if err != nil {
			slog.Error("cannot register scale target watch", "namespace", ns)
			continue
		}
		writer := func(obj any) {
			names, _ := writerTargets(obj)
			for _, name := range names {
				if app := w.apps[name]; app != "" {
					q.Add(app)
				}
			}
		}
		_, err = w.writers.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc: writer, DeleteFunc: writer, UpdateFunc: func(oldObj, newObj any) {
				old, u := oldObj.(*unstructured.Unstructured), newObj.(*unstructured.Unstructured)
				if !reflect.DeepEqual(old.Object["spec"], u.Object["spec"]) {
					writer(old)
					writer(u)
				}
			},
		})
		if err != nil {
			slog.Error("cannot register autoscaler watch", "namespace", ns)
			continue
		}
		if err := w.slots.SetTransform(func(obj any) (any, error) {
			if u, ok := obj.(*metav1.PartialObjectMetadata); ok {
				u.ManagedFields, u.Annotations = nil, nil
			}
			return obj, nil
		}); err != nil {
			slog.Error("cannot configure deployment watch", "namespace", ns)
			continue
		}
		// An HPA need not make a new request when pods become unavailable.
		// Coalesce bursts of status updates for both slots of the same service.
		slot := func(obj any) {
			if tombstone, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = tombstone.Obj
			}
			u, ok := obj.(*metav1.PartialObjectMetadata)
			if !ok {
				return
			}
			name, ok := strings.CutSuffix(u.Name, "-"+u.Labels[slotKey])
			if app := w.apps[name]; ok && app != "" {
				q.AddAfter(app, 150*time.Millisecond)
			}
		}
		_, err = w.slots.AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc: slot, DeleteFunc: slot, UpdateFunc: func(oldObj, newObj any) { slot(newObj) },
		})
		if err != nil {
			slog.Error("cannot register deployment watch", "namespace", ns)
			continue
		}
		group.Go(func() error { w.slots.RunWithContext(ctx); return nil })
		group.Go(func() error { w.writers.RunWithContext(ctx); return nil })
		group.Go(func() error { w.targets.RunWithContext(ctx); return nil })
	}
	for range 4 {
		group.Go(func() error {
			for {
				app, stop := q.Get()
				if stop {
					return nil
				}
				b, _ := a.scaleFor(app)
				pending, err := b.reconcile(ctx)
				if err != nil && !apierrors.IsNotFound(err) {
					if q.NumRequeues(app) == 0 && !apierrors.IsConflict(err) && ctx.Err() == nil {
						slog.Warn("scale reconciliation pending", "application", app, "class", errorClass(err))
					}
					q.AddRateLimited(app)
				} else {
					q.Forget(app)
					// Deployment events drive convergence. Retain a slow retry
					// for an unsettled request across a watch interruption.
					if pending {
						delay := time.Second
						if a.watches[b.namespace].slots.HasSynced() {
							delay = 30 * time.Second
						}
						q.AddAfter(app, delay)
					}
				}
				q.Done(app)
			}
		})
	}
	<-ctx.Done()
	q.ShutDown()
	_ = group.Wait()
}
