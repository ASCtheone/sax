package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	corev1 "k8s.io/api/core/v1"
)

// Image volumes (volumes[].image): an OCI image's files, mounted read-only.
// The agent pulls the image (by the volume's pull policy) and fills a
// volume of the pod's with its files once, before the pod's containers
// mount it: the engine exports a container made from the image, never
// started, into the volume's import.

// FillVolumeFromImage fills volume name with image's files. A volume that
// has files already (filled before the agent restarted) is left as it is.
func (d *dockerEngine) FillVolumeFromImage(ctx context.Context, name, image string) error {
	var made struct{ ID string }
	body := map[string]any{"Image": image, "Entrypoint": []string{"/"}, "Labels": map[string]string{}}
	if err := d.call(ctx, http.MethodPost, "/containers/create", nil, body, &made); err != nil {
		return fmt.Errorf("a container of image %s: %w", image, err)
	}
	defer func() { _ = d.Remove(context.WithoutCancel(ctx), made.ID) }()
	exp, err := d.do(ctx, http.MethodGet, "/containers/"+made.ID+"/export", nil, nil, "")
	if err != nil {
		return fmt.Errorf("export image %s: %w", image, err)
	}
	defer exp.Body.Close()
	resp, err := d.do(ctx, http.MethodPut, "/sax/volumes/"+url.PathEscape(name)+"/import", nil, exp.Body, "application/x-tar")
	var apiErr *apiError
	switch {
	case err == nil:
		resp.Body.Close()
		return nil
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict:
		return nil // filled already
	}
	return fmt.Errorf("fill volume %s from image %s: %w", name, image, err)
}

// imagePullPolicy is an image volume's pull policy, defaulted as
// upstream's: Always for :latest or no tag, else IfNotPresent.
func imagePullPolicy(src *corev1.ImageVolumeSource) corev1.PullPolicy {
	switch {
	case src.PullPolicy != "":
		return src.PullPolicy
	case latestTag(src.Reference):
		return corev1.PullAlways
	}
	return corev1.PullIfNotPresent
}

// latestTag is whether image is untagged or :latest, without a digest.
func latestTag(image string) bool {
	for i := len(image) - 1; i >= 0; i-- {
		switch image[i] {
		case '@':
			return false
		case '/':
			return true
		case ':':
			return image[i+1:] == "latest"
		}
	}
	return true
}

// fillImage makes and fills an image volume, once.
func (v *volumes) fillImage(ctx context.Context, p *corev1.Pod, vol *corev1.Volume, name string) error {
	if v.made[name] {
		return nil
	}
	src := vol.Image
	if src.Reference == "" {
		return errors.New("an image volume needs an image reference")
	}
	if v.pull != nil {
		if err := v.pull(ctx, src.Reference, imagePullPolicy(src)); err != nil {
			return fmt.Errorf("pull %s: %w", src.Reference, err)
		}
	}
	labels := map[string]string{ManagedLabel: "true", PodUIDLabel: string(p.UID)}
	if err := v.engine.CreateVolume(ctx, name, labels); err != nil {
		return err
	}
	if err := v.engine.FillVolumeFromImage(ctx, name, src.Reference); err != nil {
		return err
	}
	v.made[name] = true
	return nil
}
