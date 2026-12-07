# Generate a ModuleTemplate Custom Resource

A ModuleTemplate custom resource (CR) represents a module in a particular version. Use modulectl to generate a ModuleTemplate CR for your module.

## Prerequisites

- You have modulectl installed. See the [releases page](https://github.com/kyma-project/modulectl/releases).

- You have [Open Component Model (OCM) CLI](https://github.com/open-component-model/ocm) installed.

## Procedure

1. Generate a scaffold with the required configuration files for your module.

   a. Run `modulectl scaffold` to generate the required configuration files.

    ```bash
    modulectl scaffold \
        --module-name="kyma-project.io/module/<your-module-name>" \
        --module-version="1.0.0" \
        --module-team="<your-team>"
      ```
      
      The command generates the following files:

   - `module-config.yaml`: module metadata and configuration
   - `manifest.yaml`: Kubernetes resources to deploy when the module is enabled

    b. Edit `manifest.yaml` to include all Kubernetes resources your module requires.

    c. Edit `module-config.yaml` to fill in the correct metadata. The base structure is the same for all modules. No additional fields are required beyond the base configuration. See the following example:

      ```yaml
      name: kyma-project.io/module/<your-module-name>
      version: 0.0.1
      manifest: ./manifest.yaml
      repository: https://github.com/<your-org>/<your-module>
      team: <your-team>
      documentation: https://<your-docs-url>
      icons:
        - name: icon
          url: https://<your-icon-url>
      defaultCR: ./default-cr.yaml         # optional
      manager:
        group: apps
        version: v1
        kind: Deployment
        namespace: <your-module-namespace>
      ```

2. Create the ModuleTemplate CR and the OCM component descriptor.

   ```bash
   modulectl create --config-file=module-config.yaml
   ```

   The command creates the following files:

     - `template.yaml`: the ModuleTemplate CR to submit to your module repository
     - `component-constructor.yaml`: the OCM component descriptor used to push the component to a registry

   To validate your configuration without pushing to a registry, run:

   ```bash
   modulectl create \
     --config-file=module-config.yaml \
     --disable-ocm-registry-push
   ```

3. Use the OCM CLI to package the component into a Common Transport Format (CTF) archive and push it to your target registry. Use any registry compatible with Open Container Initiativ (OCI) as the push target.

   ```bash
   ocm add componentversions \
     --create \
     --file ./component-ctf \
     component-constructor.yaml

   ocm transfer ctf \
     --overwrite \
     ./component-ctf \
     <your-registry>
   ```

## Related Information

- [OCM CLI](https://github.com/open-component-model/ocm)
- [ModuleTemplate Custom Resource](https://github.com/kyma-project/lifecycle-manager/blob/main/docs/contributor/resources/03-moduletemplate.md)
- [Creating ModuleTemplates with modulectl and OCM CLI](https://github.com/kyma-project/lifecycle-manager/blob/main/docs/contributor/14-creating-moduletemplate.md)