package templategenerator

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"

	"github.com/kyma-project/lifecycle-manager/api/shared"
	"github.com/kyma-project/lifecycle-manager/api/v1beta2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/yaml"

	commonerrors "github.com/kyma-project/modulectl/internal/common/errors"
	"github.com/kyma-project/modulectl/internal/service/contentprovider"
)

var ErrEmptyModuleConfig = errors.New("can not generate module template from empty module config")

type FileSystem interface {
	WriteFile(path, content string) error
}

type Service struct {
	fileSystem FileSystem
}

func NewService(fileSystem FileSystem) (*Service, error) {
	if fileSystem == nil {
		return nil, fmt.Errorf("fileSystem must not be nil: %w", commonerrors.ErrInvalidArg)
	}

	return &Service{
		fileSystem: fileSystem,
	}, nil
}

// moduleTemplateMetadata mirrors ObjectMeta but keeps Namespace without omitempty
// so that an empty namespace is always serialized as namespace: "".
type moduleTemplateMetadata struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

// moduleTemplateSpec is a local mirror of v1beta2.ModuleTemplateSpec used for safe, typed
// YAML marshaling. It omits channel and mandatory (unused, and absent from upstream omitempty)
// so they are never serialized into the generated ModuleTemplate.
type moduleTemplateSpec struct {
	ModuleName          string                     `json:"moduleName,omitempty"`
	Version             string                     `json:"version,omitempty"`
	RequiresDowntime    bool                       `json:"requiresDowntime"`
	Descriptor          runtime.RawExtension       `json:"descriptor"`
	Data                *unstructured.Unstructured `json:"data,omitempty"`
	Info                *v1beta2.ModuleInfo        `json:"info,omitempty"`
	AssociatedResources []metav1.GroupVersionKind  `json:"associatedResources,omitempty"`
	Manager             *v1beta2.Manager           `json:"manager,omitempty"`
	Resources           []v1beta2.Resource         `json:"resources,omitempty"`
}

// moduleTemplateOutput is an intermediate struct used for safe, typed YAML marshaling.
// It avoids text/template string interpolation so that attacker-controlled field values
// (icons, GVK strings, manager names, resource names) cannot inject YAML metacharacters.
type moduleTemplateOutput struct {
	APIVersion string                 `json:"apiVersion"`
	Kind       string                 `json:"kind"`
	Metadata   moduleTemplateMetadata `json:"metadata"`
	Spec       moduleTemplateSpec     `json:"spec"`
}

func (s *Service) GenerateModuleTemplate(
	moduleConfig *contentprovider.ModuleConfig,
	data []byte,
	isCrdClusterScoped bool,
	templateOutput string,
) error {
	if moduleConfig == nil {
		return ErrEmptyModuleConfig
	}

	labels := generateLabels(moduleConfig)
	annotations := generateAnnotations(moduleConfig, isCrdClusterScoped)

	shortName := extractShortName(moduleConfig.Name)
	labels[shared.ModuleName] = shortName
	moduleTemplateName := shortName + "-" + moduleConfig.Version

	spec, err := buildSpec(moduleConfig, shortName, data)
	if err != nil {
		return err
	}

	output := moduleTemplateOutput{
		APIVersion: "operator.kyma-project.io/v1beta2",
		Kind:       "ModuleTemplate",
		Metadata: moduleTemplateMetadata{
			Name:      moduleTemplateName,
			Namespace: "",
		},
		Spec: spec,
	}

	raw, err := yaml.Marshal(output)
	if err != nil {
		return fmt.Errorf("failed to marshal module template: %w", err)
	}

	result := injectQuotedMetadata(string(raw), labels, annotations)

	if err = s.fileSystem.WriteFile(templateOutput, result); err != nil {
		return fmt.Errorf("failed to write file: %w", err)
	}

	return nil
}

// buildSpec constructs the moduleTemplateSpec from a ModuleConfig.
func buildSpec(
	moduleConfig *contentprovider.ModuleConfig,
	shortName string,
	data []byte,
) (moduleTemplateSpec, error) {
	spec := moduleTemplateSpec{
		ModuleName:          shortName,
		Version:             moduleConfig.Version,
		RequiresDowntime:    moduleConfig.RequiresDowntime,
		Descriptor:          runtime.RawExtension{Raw: []byte("{}")},
		Info:                buildModuleInfo(moduleConfig),
		Manager:             buildManager(moduleConfig.Manager),
		AssociatedResources: buildAssociatedResources(moduleConfig.AssociatedResources),
	}

	if len(data) > 0 {
		unstructuredCR, err := parseDefaultCRUnstructured(data)
		if err != nil {
			return moduleTemplateSpec{}, fmt.Errorf("failed to parse cr data: %w", err)
		}
		spec.Data = unstructuredCR
	}

	resources := buildResources(moduleConfig)
	if len(resources) > 0 {
		spec.Resources = resources
	}

	return spec, nil
}

// buildModuleInfo constructs the ModuleInfo section of the spec.
func buildModuleInfo(moduleConfig *contentprovider.ModuleConfig) *v1beta2.ModuleInfo {
	info := &v1beta2.ModuleInfo{
		Repository:    moduleConfig.Repository,
		Documentation: moduleConfig.Documentation,
	}
	for _, name := range sortedKeys(moduleConfig.Icons) {
		info.Icons = append(info.Icons, v1beta2.ModuleIcon{
			Name: name,
			Link: moduleConfig.Icons[name],
		})
	}
	return info
}

// buildManager converts contentprovider.Manager to v1beta2.Manager.
func buildManager(manager *contentprovider.Manager) *v1beta2.Manager {
	if manager == nil {
		return nil
	}
	return &v1beta2.Manager{
		Name:      manager.Name,
		Namespace: manager.Namespace,
		Group:     manager.Group,
		Version:   manager.Version,
		Kind:      manager.Kind,
	}
}

// buildAssociatedResources converts []*metav1.GroupVersionKind to []metav1.GroupVersionKind.
func buildAssociatedResources(in []*metav1.GroupVersionKind) []metav1.GroupVersionKind {
	if len(in) == 0 {
		return nil
	}
	out := make([]metav1.GroupVersionKind, 0, len(in))
	for _, gvk := range in {
		if gvk == nil {
			continue
		}
		out = append(out, metav1.GroupVersionKind{
			Group:   gvk.Group,
			Version: gvk.Version,
			Kind:    gvk.Kind,
		})
	}
	return out
}

// buildResources merges rawManifest and explicitly provided resources into []v1beta2.Resource.
func buildResources(moduleConfig *contentprovider.ModuleConfig) []v1beta2.Resource {
	combined := contentprovider.Resources{}
	if moduleConfig.Manifest.IsURL() {
		combined["rawManifest"] = moduleConfig.Manifest.String()
	}
	if len(moduleConfig.Resources) > 0 {
		combined = copyEntries(combined, moduleConfig.Resources)
	}

	if len(combined) == 0 {
		return nil
	}

	resources := make([]v1beta2.Resource, 0, len(combined))
	for _, name := range sortedKeys(combined) {
		resources = append(resources, v1beta2.Resource{
			Name: name,
			Link: combined[name],
		})
	}
	return resources
}

// parseDefaultCRUnstructured parses YAML bytes into an unstructured.Unstructured for Spec.Data.
func parseDefaultCRUnstructured(data []byte) (*unstructured.Unstructured, error) {
	var obj map[string]any
	if err := yaml.Unmarshal(data, &obj); err != nil {
		return nil, fmt.Errorf("failed to unmarshal cr data: %w", err)
	}
	return &unstructured.Unstructured{Object: obj}, nil
}

// injectQuotedMetadata inserts quoted-key labels and annotations into the YAML string
// produced by marshaling the struct. It places them after the "namespace: """
// line in the metadata block, matching the format expected by callers.
//
// Both keys and values are serialized with Go's %q verb so that YAML consumers
// receive them as plain double-quoted strings — identical to the behaviour of the
// former text/template that used printf "%q" for every label and annotation entry.
func injectQuotedMetadata(yamlStr string, labels, annotations map[string]string) string {
	nsLine := "  namespace: \"\"\n"
	var extra bytes.Buffer

	if len(labels) > 0 {
		extra.WriteString("  labels:\n")
		for _, key := range sortedKeys(labels) {
			fmt.Fprintf(&extra, "    %q: %q\n", key, labels[key])
		}
	}

	if len(annotations) > 0 {
		extra.WriteString("  annotations:\n")
		for _, key := range sortedKeys(annotations) {
			fmt.Fprintf(&extra, "    %q: %q\n", key, annotations[key])
		}
	}

	if extra.Len() == 0 {
		return yamlStr
	}

	return strings.Replace(yamlStr, nsLine, nsLine+extra.String(), 1)
}

// sortedKeys returns the keys of a map[string]string in sorted order for deterministic output.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func generateLabels(config *contentprovider.ModuleConfig) map[string]string {
	labels := config.Labels

	if labels == nil {
		labels = make(map[string]string)
	}

	if config.Beta {
		labels[shared.BetaLabel] = shared.EnableLabelValue
	}

	if config.Internal {
		labels[shared.InternalLabel] = shared.EnableLabelValue
	}

	return labels
}

func generateAnnotations(config *contentprovider.ModuleConfig, isCrdClusterScoped bool) map[string]string {
	annotations := config.Annotations
	if annotations == nil {
		annotations = make(map[string]string)
	}
	if isCrdClusterScoped {
		annotations[shared.IsClusterScopedAnnotation] = shared.EnableLabelValue
	} else {
		annotations[shared.IsClusterScopedAnnotation] = shared.DisableLabelValue
	}
	return annotations
}

// extractShortName extracts the last segment from a module name path.
// For example, "kyma-project.io/module/telemetry" returns "telemetry".
func extractShortName(moduleName string) string {
	parts := strings.Split(moduleName, "/")
	if len(parts) == 0 {
		return ""
	}
	return parts[len(parts)-1]
}

// copyEntries copies entries from src map to dst map, allocating dst if it is nil.
func copyEntries(dst map[string]string, src map[string]string) map[string]string {
	if len(src) > 0 {
		if dst == nil {
			dst = make(map[string]string)
		}
		maps.Copy(dst, src)
	}
	return dst
}
