"""Generate independently cacheable Helm manifests for deployment value tests."""

def profile_env(outputs):
    """Map declared output filenames to the paths used by source-checkout tests under Bazel."""
    return {
        "VALUE_TEST_RENDER_" + output.split("-render.")[0].upper(): "$(rootpath :" + output + ")"
        for output in outputs
    }

def _render_values_impl(ctx):
    plans = {f.basename[:-3]: f for f in ctx.files.plans}
    catalogs = {f.basename[:-5]: f for f in ctx.files.catalogs}
    for out in ctx.outputs.bundles:
        suite = out.basename[:-len("-renders.zip")]
        plan = plans[suite]
        catalog = catalogs[suite]
        ctx.actions.run(
            executable = ctx.attr._build_bundle[DefaultInfo].files_to_run,
            inputs = depset([plan, catalog, ctx.file.values], transitive = [ctx.attr.chart[DefaultInfo].files]),
            tools = [ctx.attr.helm[DefaultInfo].files_to_run],
            outputs = [out],
            arguments = [plan.path, catalog.path, ctx.file.chart_yaml.dirname, ctx.file.values.path, ctx.executable.helm.path, out.path],
            mnemonic = "RenderFactoryCases",
        )
    profiles = {f.basename.split(".")[0]: f for f in ctx.files.overrides}
    common = {f.basename[:-5]: f for f in ctx.files.common_args}
    for out in ctx.outputs.manifests:
        name = out.basename.split("-render.")[0]
        profile = None if name == "deploy" else profiles[name]
        values = ctx.file.autoscaling_values if name.startswith("scaling_") else ctx.file.values
        inputs = [ctx.file.chart_yaml, values]
        args = ctx.actions.args()
        args.add(ctx.executable.helm)
        args.add(out)
        args.add(ctx.file.chart_yaml.dirname)
        args.add(values)
        base = common.get(name.split("_")[0])
        if base:
            inputs.append(base)
            args.add(base)
        if profile:
            inputs.append(profile)
            args.add(profile)
        ctx.actions.run(
            executable = ctx.executable._renderer,
            inputs = depset(inputs, transitive = [ctx.attr.chart[DefaultInfo].files]),
            tools = [ctx.attr.helm[DefaultInfo].files_to_run],
            outputs = [out],
            arguments = [args],
            mnemonic = "RenderFactoryValues",
        )

render_values = rule(
    implementation = _render_values_impl,
    attrs = {
        "_build_bundle": attr.label(default = "//projects/factory/chart/fixtures:build_bundle", executable = True, cfg = "exec"),
        "plans": attr.label_list(allow_files = [".py"]),
        "catalogs": attr.label_list(allow_files = [".json"]),
        "bundles": attr.output_list(),
        "_renderer": attr.label(default = ":render_profile.sh", allow_single_file = True, executable = True, cfg = "exec"),
        "autoscaling_values": attr.label(allow_single_file = True, mandatory = True),
        "common_args": attr.label_list(allow_files = [".args"]),
        "chart": attr.label(mandatory = True),
        "chart_yaml": attr.label(allow_single_file = True, mandatory = True),
        "helm": attr.label(executable = True, cfg = "exec", default = "@multitool//tools/helm"),
        "manifests": attr.output_list(mandatory = True),
        "overrides": attr.label_list(allow_files = [".yaml", ".args"]),
        "values": attr.label(allow_single_file = True, mandatory = True),
    },
)
