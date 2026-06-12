// 1.7/D.18 п.3 — бюджеты wake-критических API-вызовов: PATCH пода (labels — путь claim'а),
// CREATE NetworkPolicy, и watch-латентность (PATCH-ответ → событие у watcher'а). kube-burner этого
// не меряет (он про create/churn), поэтому свой замер на client-go. Вывод: CSV + квантили на stderr.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

func q(lat []float64, p float64) float64 {
	if len(lat) == 0 {
		return 0
	}
	s := append([]float64(nil), lat...)
	sort.Float64s(s)
	i := int(float64(len(s)-1) * p)
	return s[i]
}

func summarize(name string, lat []float64) {
	fmt.Fprintf(os.Stderr, "%s: n=%d p50=%.1fms p90=%.1fms p99=%.1fms max=%.1fms\n",
		name, len(lat), q(lat, 0.5), q(lat, 0.9), q(lat, 0.99), q(lat, 1.0))
}

func main() {
	var (
		kubeconfig = flag.String("kubeconfig", os.Getenv("KUBECONFIG"), "")
		ns         = flag.String("ns", "apibudget", "")
		mode       = flag.String("mode", "patch", "patch | netpol | setup | teardown")
		n          = flag.Int("n", 200, "итераций")
		targets    = flag.Int("targets", 20, "целевых подов (setup)")
		image      = flag.String("image", "", "образ целевых подов (setup)")
		out        = flag.String("out", "", "CSV-файл (append)")
	)
	flag.Parse()
	cfg, err := clientcmd.BuildConfigFromFlags("", *kubeconfig)
	if err != nil {
		log.Fatal(err)
	}
	cfg.QPS, cfg.Burst = 100, 200
	cs := kubernetes.NewForConfigOrDie(cfg)
	ctx := context.Background()

	var w *os.File
	if *out != "" {
		w, err = os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			log.Fatal(err)
		}
		defer w.Close()
	}
	row := func(format string, a ...any) {
		if w != nil {
			fmt.Fprintf(w, format, a...)
		}
	}

	switch *mode {
	case "setup": // ns + целевые поды (claim-мишени)
		_, _ = cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: *ns}}, metav1.CreateOptions{})
		for i := 0; i < *targets; i++ {
			p := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("target-%d", i), Labels: map[string]string{"app": "apibudget"}},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: "c", Image: *image, Command: []string{"sleep", "86400"}, // busybox-совместимо
				}}},
			}
			if _, err := cs.CoreV1().Pods(*ns).Create(ctx, p, metav1.CreateOptions{}); err != nil {
				log.Printf("create target-%d: %v", i, err)
			}
		}
		fmt.Println("setup done")

	case "teardown":
		_ = cs.CoreV1().Namespaces().Delete(ctx, *ns, metav1.DeleteOptions{})
		fmt.Println("teardown requested")

	case "patch": // PATCH labels по кругу целей + watch-латентность
		pods, err := cs.CoreV1().Pods(*ns).List(ctx, metav1.ListOptions{LabelSelector: "app=apibudget"})
		if err != nil || len(pods.Items) == 0 {
			log.Fatalf("нет целевых подов (mode=setup сначала): %v", err)
		}
		wi, err := cs.CoreV1().Pods(*ns).Watch(ctx, metav1.ListOptions{LabelSelector: "app=apibudget"})
		if err != nil {
			log.Fatal(err)
		}
		defer wi.Stop()
		// watcher: фиксируем момент прихода события с меткой итерации
		seen := make(chan [2]string, 1024)
		go func() {
			for ev := range wi.ResultChan() {
				if ev.Type != watch.Modified {
					continue
				}
				if p, ok := ev.Object.(*corev1.Pod); ok {
					if v := p.Labels["iter"]; v != "" {
						seen <- [2]string{v, fmt.Sprint(time.Now().UnixNano())}
					}
				}
			}
		}()
		watchAt := map[string]int64{}
		drain := func() {
			for {
				select {
				case kv := <-seen:
					var t int64
					fmt.Sscan(kv[1], &t)
					if _, dup := watchAt[kv[0]]; !dup {
						watchAt[kv[0]] = t
					}
				default:
					return
				}
			}
		}
		var apiLat []float64
		started := map[string]int64{}
		for i := 0; i < *n; i++ {
			pod := pods.Items[i%len(pods.Items)].Name
			iter := fmt.Sprintf("i%d", i)
			patch := []byte(fmt.Sprintf(`{"metadata":{"labels":{"iter":%q}}}`, iter))
			t0 := time.Now()
			_, err := cs.CoreV1().Pods(*ns).Patch(ctx, pod, types.StrategicMergePatchType, patch, metav1.PatchOptions{})
			ms := float64(time.Since(t0).Microseconds()) / 1000
			if err != nil {
				log.Printf("patch %s: %v", pod, err)
				continue
			}
			started[iter] = t0.UnixNano()
			apiLat = append(apiLat, ms)
			row("patch,%d,%s,%.2f\n", i, pod, ms)
			drain()
		}
		time.Sleep(2 * time.Second)
		drain()
		var watchLat []float64
		for iter, t0 := range started {
			if t1, ok := watchAt[iter]; ok {
				watchLat = append(watchLat, float64(t1-t0)/1e6)
			}
		}
		summarize("patch_api", apiLat)
		summarize("watch_after_patch", watchLat)
		for i := range watchLat {
			row("watch,%d,,%.2f\n", i, watchLat[i])
		}

	case "netpol": // CREATE NetworkPolicy (вызов API; enforcement — kube-burner netpolLatency)
		var lat []float64
		for i := 0; i < *n; i++ {
			np := &netv1.NetworkPolicy{
				ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("apib-np-%d", i)},
				Spec: netv1.NetworkPolicySpec{
					PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"claim": fmt.Sprintf("c%d", i)}},
					Ingress: []netv1.NetworkPolicyIngressRule{{
						From:  []netv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"role": "router"}}}},
						Ports: []netv1.NetworkPolicyPort{{Port: &intstr.IntOrString{IntVal: 55433}}},
					}},
				},
			}
			t0 := time.Now()
			_, err := cs.NetworkingV1().NetworkPolicies(*ns).Create(ctx, np, metav1.CreateOptions{})
			ms := float64(time.Since(t0).Microseconds()) / 1000
			if err != nil {
				log.Printf("np %d: %v", i, err)
				continue
			}
			lat = append(lat, ms)
			row("netpol_create,%d,,%.2f\n", i, ms)
		}
		summarize("netpol_create", lat)
		for i := 0; i < *n; i++ { // прибрать за собой
			_ = cs.NetworkingV1().NetworkPolicies(*ns).Delete(ctx, fmt.Sprintf("apib-np-%d", i), metav1.DeleteOptions{})
		}

	default:
		log.Fatal("mode: setup | patch | netpol | teardown")
	}
}
