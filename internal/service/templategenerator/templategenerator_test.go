package templategenerator_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/kyma-project/modulectl/internal/service/contentprovider"
	"github.com/kyma-project/modulectl/internal/service/templategenerator"
)

func TestNew_WhenCalledWithNilDependencies_ReturnsError(t *testing.T) {
	_, err := templategenerator.NewService(nil)

	require.Error(t, err)
}

func TestGenerateModuleTemplate_WhenCalledWithNilConfig_ReturnsError(t *testing.T) {
	svc, _ := templategenerator.NewService(&mockFileSystem{})

	err := svc.GenerateModuleTemplate(nil, nil, false, "")

	require.Error(t, err)
	require.ErrorIs(t, err, templategenerator.ErrEmptyModuleConfig)
}

func TestGenerateModuleTemplate_Success(t *testing.T) {
	commonManifestValue := "https://github.com/kyma-project/template-operator/releases/" +
		"download/1.0.1/template-operator.yaml"
	commonManifest := contentprovider.MustUrlOrLocalFile(commonManifestValue)

	defaultData := []byte(`apiVersion: operator.kyma-project.io/v1alpha1
kind: Sample
metadata:
  name: sample-yaml
spec:
  resourceFilePath: "./module-data.yaml"
`)

	tests := []struct {
		name         string
		data         []byte
		moduleConfig *contentprovider.ModuleConfig
		assertions   func(*testing.T, *mockFileSystem)
	}{
		{
			name: "With Resources",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:        "example.com/component",
				Version:     "1.0.0",
				Labels:      map[string]string{"key": "value"},
				Annotations: map[string]string{"annotation": "value"},
				Manifest:    commonManifest,
				Resources: contentprovider.Resources{
					"someResource": "https://some.other/location/template-operator.yaml",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				assertCommonTemplateProperties(t, mockFS)
				require.Equal(t, "output.yaml", mockFS.path)

				require.Contains(t, mockFS.writtenTemplate, commonManifest.String())
				require.Contains(t, mockFS.writtenTemplate, "someResource")
				require.Contains(t, mockFS.writtenTemplate, "https://some.other/location/template-operator.yaml")
			},
		},
		{
			name: "With Default CR Starting With Dashes",
			data: []byte(`---
apiVersion: operator.kyma-project.io/v1alpha1
kind: Sample
metadata:
  name: sample-yaml
spec:
   resourceFilePath: "./module-data.yaml"
`),
			moduleConfig: &contentprovider.ModuleConfig{
				Name:        "example.com/component",
				Version:     "1.0.0",
				Labels:      map[string]string{"key": "value"},
				Annotations: map[string]string{"annotation": "value"},
				Manifest:    commonManifest,
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				assertCommonTemplateProperties(t, mockFS)
			},
		},
		{
			name: "With Overwritten Raw Manifest",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:     "example.com/component",
				Manifest: commonManifest,
				Resources: contentprovider.Resources{
					"rawManifest": "https://some.other/location/template-operator.yaml",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				require.Contains(t, mockFS.writtenTemplate, "https://some.other/location/template-operator.yaml")
				require.NotContains(t, mockFS.writtenTemplate, commonManifest.String())
			},
		},
		{
			name: "With Associated Resources",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:        "example.com/component",
				Version:     "1.0.0",
				Labels:      map[string]string{"key": "value"},
				Annotations: map[string]string{"annotation": "value"},
				AssociatedResources: []*metav1.GroupVersionKind{
					{
						Group:   "networking.istio.io",
						Version: "v1alpha3",
						Kind:    "Gateway",
					},
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				assertCommonTemplatePropertiesWithoutRawManifest(t, mockFS)
				require.Contains(t, mockFS.writtenTemplate, "associatedResources")
				require.Contains(t, mockFS.writtenTemplate, "networking.istio.io")
				require.Contains(t, mockFS.writtenTemplate, "v1alpha3")
				require.Contains(t, mockFS.writtenTemplate, "Gateway")
			},
		},
		{
			name: "With Manager",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:        "example.com/component",
				Version:     "1.0.0",
				Labels:      map[string]string{"key": "value"},
				Annotations: map[string]string{"annotation": "value"},
				Manager: &contentprovider.Manager{
					Name:      "manager-name",
					Namespace: "manager-ns",
					Group:     "apps",
					Version:   "v1",
					Kind:      "Deployment",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				assertCommonTemplatePropertiesWithoutRawManifest(t, mockFS)
				require.Contains(t, mockFS.writtenTemplate, "manager-name")
				require.Contains(t, mockFS.writtenTemplate, "manager-ns")
				require.Contains(t, mockFS.writtenTemplate, "apps")
				require.Contains(t, mockFS.writtenTemplate, "v1")
				require.Contains(t, mockFS.writtenTemplate, "Deployment")
				require.Equal(t, 2, strings.Count(mockFS.writtenTemplate, "namespace"))
			},
		},
		{
			name: "With Manager Without Namespace",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:        "example.com/component",
				Version:     "1.0.0",
				Labels:      map[string]string{"key": "value"},
				Annotations: map[string]string{"annotation": "value"},
				Manager: &contentprovider.Manager{
					Name:    "manager-name",
					Group:   "apps",
					Version: "v1",
					Kind:    "Deployment",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				assertCommonTemplatePropertiesWithoutRawManifest(t, mockFS)
				require.Contains(t, mockFS.writtenTemplate, "manager-name")
				require.Contains(t, mockFS.writtenTemplate, "apps")
				require.Contains(t, mockFS.writtenTemplate, "v1")
				require.Contains(t, mockFS.writtenTemplate, "Deployment")
				require.Equal(t, 1, strings.Count(mockFS.writtenTemplate, "namespace"))
			},
		},
		{
			name: "With Requires Downtime True",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:             "example.com/component",
				Version:          "1.0.0",
				Labels:           map[string]string{"key": "value"},
				Annotations:      map[string]string{"annotation": "value"},
				RequiresDowntime: true,
				Manifest:         commonManifest,
				Resources: contentprovider.Resources{
					"someResource": "https://some.other/location/template-operator.yaml",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				assertCommonTemplateProperties(t, mockFS)
				require.Contains(t, mockFS.writtenTemplate, "requiresDowntime: true")
			},
		},
		{
			name: "With Requires Downtime False",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:             "example.com/component",
				Version:          "1.0.0",
				Labels:           map[string]string{"key": "value"},
				Annotations:      map[string]string{"annotation": "value"},
				RequiresDowntime: false,
				Manifest:         commonManifest,
				Resources: contentprovider.Resources{
					"someResource": "https://some.other/location/template-operator.yaml",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				assertCommonTemplateProperties(t, mockFS)
				require.Contains(t, mockFS.writtenTemplate, "requiresDowntime: false")
			},
		},
		{
			name: "With No Default CR",
			data: nil,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:        "example.com/component",
				Version:     "1.0.0",
				Labels:      map[string]string{"key": "value"},
				Annotations: map[string]string{"annotation": "value"},
				Manifest:    commonManifest,
				Resources: contentprovider.Resources{
					"someResource": "https://some.other/location/template-operator.yaml",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				require.NotContains(t, mockFS.writtenTemplate, "kind: Sample")
			},
		},
		{
			name: "Internal Module",
			data: nil,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:        "example.com/component",
				Version:     "1.0.0",
				Labels:      map[string]string{"key": "value"},
				Annotations: map[string]string{"annotation": "value"},
				Manifest: contentprovider.MustUrlOrLocalFile(
					"https://github.com/kyma-project/template-operator/releases/download/1.0.1/template-operator.yaml",
				),
				Resources: contentprovider.Resources{
					"someResource": "https://some.other/location/template-operator.yaml",
				},
				Internal: true,
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				require.NotContains(t, mockFS.writtenTemplate, "kind: Sample")
				require.Contains(t, mockFS.writtenTemplate, "\"operator.kyma-project.io/internal\": \"true\"")
			},
		},
		{
			name: "Beta Module",
			data: nil,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:        "example.com/component",
				Version:     "1.0.0",
				Labels:      map[string]string{"key": "value"},
				Annotations: map[string]string{"annotation": "value"},
				Manifest: contentprovider.MustUrlOrLocalFile(
					"https://github.com/kyma-project/template-operator/releases/download/1.0.1/template-operator.yaml",
				),
				Resources: contentprovider.Resources{
					"someResource": "https://some.other/location/template-operator.yaml",
				},
				Beta: true,
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				require.NotContains(t, mockFS.writtenTemplate, "kind: Sample")
				require.Contains(t, mockFS.writtenTemplate, "\"operator.kyma-project.io/beta\": \"true\"")
			},
		},
		{
			name: "Descriptor Is Always Empty",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:        "example.com/component",
				Version:     "1.0.0",
				Labels:      map[string]string{"key": "value"},
				Annotations: map[string]string{"annotation": "value"},
				Manifest:    commonManifest,
				Resources: contentprovider.Resources{
					"someResource": "https://some.other/location/template-operator.yaml",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				require.Contains(t, mockFS.writtenTemplate, "descriptor: {}")
			},
		},
		{
			name: "Injection Regression: Icon name with newline",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:    "example.com/component",
				Version: "1.0.0",
				Icons: contentprovider.Icons{
					"default\ninjectedKey: injectedValue": "https://example.com/icon.png",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				var parsed map[string]any
				require.NoError(t, yaml.Unmarshal([]byte(mockFS.writtenTemplate), &parsed))
				require.False(t, yamlContainsKey(parsed, "injectedKey"),
					"injectedKey must not appear as a YAML key in the parsed output")
			},
		},
		{
			name: "Injection Regression: Icon name with YAML document separator",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:    "example.com/component",
				Version: "1.0.0",
				Icons: contentprovider.Icons{
					"default\n---\nkind: EvilKind": "https://example.com/icon.png",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				// No document separator must appear — a second document would not be parsed by yaml.Unmarshal.
				require.NotContains(t, mockFS.writtenTemplate, "\n---\n",
					"output must not contain a YAML document separator")
				var parsed map[string]any
				require.NoError(t, yaml.Unmarshal([]byte(mockFS.writtenTemplate), &parsed))
				require.Equal(t, "ModuleTemplate", parsed["kind"],
					"kind must remain ModuleTemplate, not be overridden by injection")
			},
		},
		{
			name: "Injection Regression: AssociatedResources GVK group with newline",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:    "example.com/component",
				Version: "1.0.0",
				AssociatedResources: []*metav1.GroupVersionKind{
					{
						Group:   "apps\ninjectedGroup: evil",
						Version: "v1",
						Kind:    "Deployment",
					},
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				var parsed map[string]any
				require.NoError(t, yaml.Unmarshal([]byte(mockFS.writtenTemplate), &parsed))
				require.False(t, yamlContainsKey(parsed, "injectedGroup"),
					"injectedGroup must not appear as a YAML key in the parsed output")
			},
		},
		{
			name: "Injection Regression: Manager name with newline",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:    "example.com/component",
				Version: "1.0.0",
				Manager: &contentprovider.Manager{
					Name:      "legit-name\ninjectedName: evil",
					Namespace: "default",
					Group:     "apps",
					Version:   "v1",
					Kind:      "Deployment",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				var parsed map[string]any
				require.NoError(t, yaml.Unmarshal([]byte(mockFS.writtenTemplate), &parsed))
				require.False(t, yamlContainsKey(parsed, "injectedName"),
					"injectedName must not appear as a YAML key in the parsed output")
			},
		},
		{
			name: "Injection Regression: Resource name with inline key payload",
			data: defaultData,
			moduleConfig: &contentprovider.ModuleConfig{
				Name:    "example.com/component",
				Version: "1.0.0",
				Resources: contentprovider.Resources{
					"rawManifest\ninjectedResource: evil": "https://example.com/manifest.yaml",
				},
			},
			assertions: func(t *testing.T, mockFS *mockFileSystem) {
				t.Helper()
				var parsed map[string]any
				require.NoError(t, yaml.Unmarshal([]byte(mockFS.writtenTemplate), &parsed))
				require.False(t, yamlContainsKey(parsed, "injectedResource"),
					"injectedResource must not appear as a YAML key in the parsed output")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mockFS := &mockFileSystem{}
			svc, _ := templategenerator.NewService(mockFS)

			err := svc.GenerateModuleTemplate(tt.moduleConfig, tt.data, true, "output.yaml")

			require.NoError(t, err)
			require.Equal(t, "output.yaml", mockFS.path)
			tt.assertions(t, mockFS)
		})
	}
}

type mockFileSystem struct {
	path, writtenTemplate string
}

func (m *mockFileSystem) WriteFile(path, content string) error {
	m.path = path
	m.writtenTemplate = content
	return nil
}

func assertCommonTemplateProperties(t *testing.T, mockFS *mockFileSystem) {
	t.Helper()
	assertCommon(t, mockFS)
	require.Contains(t, mockFS.writtenTemplate, "rawManifest")
}

func assertCommonTemplatePropertiesWithoutRawManifest(t *testing.T, mockFS *mockFileSystem) {
	t.Helper()
	assertCommon(t, mockFS)
	require.NotContains(t, mockFS.writtenTemplate, "rawManifest")
}

func assertCommon(t *testing.T, mockFS *mockFileSystem) {
	t.Helper()
	require.Contains(t, mockFS.writtenTemplate, "version: 1.0.0")
	require.Contains(t, mockFS.writtenTemplate, "moduleName: component")
	require.Contains(t, mockFS.writtenTemplate, "component-1.0.0")
	require.Contains(t, mockFS.writtenTemplate, "namespace: \"\"")
	require.NotContains(t, mockFS.writtenTemplate, "---")
	require.Contains(t, mockFS.writtenTemplate, "apiVersion: operator.kyma-project.io/v1alpha1")
	require.Contains(t, mockFS.writtenTemplate, "kind: Sample")
	require.Contains(t, mockFS.writtenTemplate, "metadata:")
	require.Contains(t, mockFS.writtenTemplate, "name: sample-yaml")
	require.Contains(t, mockFS.writtenTemplate, "spec:")
	require.Contains(t, mockFS.writtenTemplate, "descriptor:")
	require.Contains(t, mockFS.writtenTemplate, "resourceFilePath: ./module-data.yaml")
	require.NotContains(t, mockFS.writtenTemplate, "operator.kyma-project.io/beta")
	require.NotContains(t, mockFS.writtenTemplate, "operator.kyma-project.io/internal")
}

// yamlContainsKey recursively checks whether key appears as a map key anywhere in the parsed YAML tree.
func yamlContainsKey(node any, key string) bool {
	switch v := node.(type) {
	case map[string]any:
		for k, child := range v {
			if k == key {
				return true
			}
			if yamlContainsKey(child, key) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if yamlContainsKey(item, key) {
				return true
			}
		}
	}
	return false
}
