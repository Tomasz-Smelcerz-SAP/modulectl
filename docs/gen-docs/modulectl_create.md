---
title: modulectl create
---

Creates a module template and component constructor.


## Synopsis

Use this command to create a Kyma module template and component constructor file.

### Detailed description

This command allows you to create a Kyma ModuleTemplate CR and a component constructor file for use with the OCM CLI.
For more information about Kyma modules see the [documentation](https://kyma-project.io/#/06-modules/README).

### Configuration

Provide the `--config-file` flag with a config file path.
The module config file is a YAML file used to configure the following attributes for the module:

```yaml
- name:                 a string, required, the name of the module
- version:              a string, required, the version of the module
- manifest:             a string, required, reference to the manifest, must be a URL or a local file reference: bare filename only (no path separators)
- repository:           a string, required, reference to the repository, must be a URL
- team:                 a string, required, the name of the team responsible for the module in the "kyma/<your-team-name>" format (e.g., "kyma/jellyfish")
- documentation:        a string, required, reference to the documentation, must be a URL
- icons:                a map with string keys and values, required, icons used for UI
    - name:             a string, required, the name of the icon
      link:             a URL, required, the link to the icon
- defaultCR:            a string, optional, reference to a YAML file containing the default CR for the module, must be a URL or a local file reference: bare filename only (no path separators)
- security:             a string, optional, reference to a YAML file containing the security scanners config, must be a local file path
- labels:               a map with string keys and values, optional, additional labels for the generated ModuleTemplate CR
- annotations:          a map with string keys and values, optional, additional annotations for the generated ModuleTemplate CR
- manager:              an object, optional, module resource that indicates the installation readiness of the module, typically the manager deployment of the module
    name:               a string, required, the name of the module resource
    namespace:          a string, optional, the namespace of the module resource
    group:              a string, required, the API group of the module resource
    version:            a string, required, the API version of the module resource
    kind:               a string, required, the API kind of the module resource
- associatedResources:  a list of Group-Version-Kind(GVK), optional, resources that should be cleaned up with the module deletion
- ignoredEnvVars:       a list of strings, optional, names of container env vars whose values are never treated as images; all other env values that look like an image reference are
- resources:            a map with string keys and values, optional, additional resources of the module that may be fetched
    - name:             a string, required, the name of the resource
      link:             a URL, required, the link to the resource
- requiresDowntime:     a boolean, optional, default=false, indicates whether the module requires downtime to support maintenance windows during module upgrades
- namespace:            a string, optional, default=kcp-system, the namespace where the ModuleTemplate will be deployed
- internal:             a boolean, optional, default=false, indicates whether the module is internal
- beta:                 a boolean, optional, default=false, indicates whether the module is beta
```

The file referenced by the **manifest** attribute contains all the module's resources in a single, multi-document YAML file. These resources will be created in the Kyma cluster when the module is activated. If the attribute is a bare filename (no path separators), modulectl resolves its location relative to the module config file location. If it is a URL, it must be accessible from the machine where the command is executed.
The file referenced by the **defaultCR** attribute contains a default custom resource for the module that is installed along with the module. It is additionally schema-validated against the Custom Resource Definition. If the attribute is a bare filename (no path separators), modulectl resolves its location relative to the module config file location. If it is a URL, it must be accessible from the machine where the command is executed.
The CRD used for the validation must exist in the set of the module's resources.
The **resources** are copied to the ModuleTemplate **spec.resources**. If it does not have an entry named 'raw-manifest', the ModuleTemplate **spec.resources** populates this entry from the **manifest** field specified in the module config file.

### Component Constructor

This command generates a component constructor YAML file that can be used with the OCM CLI to build and push OCI artifacts.
The component constructor file contains the component descriptor metadata, including module resources, images, and git sources.


```bash
modulectl create [--config-file MODULE_CONFIG_FILE] [flags]

```

## Examples

```bash
Build a simple module
		modulectl create --config-file=/path/to/module-config-file

```

## Flags

```bash
-c, --config-file string                    Specifies the path to the module configuration file.
-h, --help                                  Provides help for the create command.
    --module-sources-git-directory string   Path to the directory containing the module sources. If not set, the current directory is used. The directory must contain a valid Git repository.
-o, --output string                         Path to write the ModuleTemplate file to (default "template.yaml").
    --output-constructor-file string        Path to write the component constructor file to (default "component-constructor.yaml").
    --skip-version-validation               Skipping image and ocm version validation
```

## See also

* [modulectl](modulectl.md)	 - Command line tool for creating Kyma modules.

