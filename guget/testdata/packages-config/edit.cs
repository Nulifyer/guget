// edit.exe PROJECT PACKAGES FEED (install|uninstall ID VERSION)...
// runs the classes nuget.exe updates a project with, through reflection: its
// commands install no package in a project and uninstall none.
using System;
using System.IO;
using System.Linq;
using System.Reflection;
using System.Threading;
using System.Threading.Tasks;

static class Edit
{
    static Assembly nuget;

    static Type Find(string name)
    {
        return nuget.GetTypes().First(t => t.Name == name && t.Namespace.StartsWith("NuGet"));
    }

    static object New(string type, params object[] args)
    {
        var all = BindingFlags.Instance | BindingFlags.Public | BindingFlags.NonPublic;
        foreach (var c in Find(type).GetConstructors(all))
        {
            var ps = c.GetParameters();
            if (ps.Length == args.Length && ps.Zip(args, (p, a) => a == null ? !p.ParameterType.IsValueType : p.ParameterType.IsInstanceOfType(a)).All(x => x))
                return c.Invoke(args);
        }
        throw new Exception("no constructor of " + type);
    }

    static void Set(object target, string name, object value)
    {
        target.GetType().GetProperty(name).SetValue(target, value);
    }

    static int Main(string[] args)
    {
        nuget = Assembly.LoadFrom("/nuget.exe");
        var msbuild = "/usr/lib/mono/msbuild/15.0/bin";
        var project = args[0];
        var logger = Find("NullLogger").GetProperty("Instance").GetValue(null);
        for (var i = 3; i < args.Length; i += 3)
        {
            var install = args[i] == "install";
            var context = New("ConsoleProjectContext", logger);
            Set(context, "ActionType", Enum.Parse(Find("NuGetActionType"), install ? "Install" : "Uninstall"));
            Set(context, "PackageExtractionContext", New("PackageExtractionContext",
                Enum.Parse(Find("PackageSaveMode"), "Defaultv2"), Enum.Parse(Find("XmlDocFileSaveMode"), "None"), null, logger));
            var system = New("MSBuildProjectSystem", msbuild, project, context);
            var target = New("MSBuildNuGetProject", system, args[1], Path.GetDirectoryName(project));
            var identity = New("PackageIdentity", args[i + 1], Find("NuGetVersion").GetMethod("Parse", new[] { typeof(string) }).Invoke(null, new object[] { args[i + 2] }));
            Task<bool> done;
            if (install)
            {
                var nupkg = File.OpenRead(Path.Combine(args[2], args[i + 1] + "." + args[i + 2] + ".nupkg"));
                var download = New("DownloadResourceResult", nupkg, args[2]);
                done = (Task<bool>)target.GetType().GetMethod("InstallPackageAsync").Invoke(target, new[] { identity, download, context, CancellationToken.None });
            }
            else
            {
                done = (Task<bool>)target.GetType().GetMethod("UninstallPackageAsync").Invoke(target, new[] { identity, context, CancellationToken.None });
            }
            if (!done.GetAwaiter().GetResult())
                throw new Exception(args[i] + " did nothing");
            system.GetType().GetMethod("Save").Invoke(system, null);
        }
        return 0;
    }
}
