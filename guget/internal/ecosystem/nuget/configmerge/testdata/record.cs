// Writes want.xml (what NuGet makes of target.xml) for each case under /cases,
// with the code of the nuget.exe at /nuget.exe. merge.xml is a .transform file
// to merge, except.xml one to take out while other.xml stays, xdt.xml an .xdt.
using System;
using System.IO;
using System.Linq;
using System.Reflection;
using System.Xml;
using System.Xml.Linq;

class Record {
  static XElement Parse(string file) { return XElement.Parse(File.ReadAllText(file), LoadOptions.PreserveWhitespace); }

  static void Main() {
    var nuget = Assembly.LoadFrom("/nuget.exe");
    var methods = nuget.GetType("NuGet.ProjectManagement.XElementExtensions", true).GetMethods();
    var merge = methods.First(m => m.Name == "MergeWith" && m.GetParameters().Length == 3);
    var except = methods.First(m => m.Name == "Except");
    var actions = nuget.GetType("NuGet.ProjectManagement.MSBuildNuGetProject", true)
      .GetMethod("GetConfigMappings", BindingFlags.NonPublic | BindingFlags.Static).Invoke(null, null);
    foreach (var dir in Directory.GetDirectories("/cases")) {
      var target = dir + "/target.xml";
      var result = new MemoryStream();
      if (File.Exists(dir + "/xdt.xml")) {
        var xdt = nuget.GetType("Microsoft.Web.XmlTransform.XmlTransformation", true);
        var logger = nuget.GetType("Microsoft.Web.XmlTransform.IXmlTransformationLogger", true);
        var transformation = xdt.GetConstructor(new[] { typeof(string), typeof(bool), logger })
          .Invoke(new object[] { File.ReadAllText(dir + "/xdt.xml"), false, null });
        var doc = (XmlDocument)Activator.CreateInstance(nuget.GetType("Microsoft.Web.XmlTransform.XmlTransformableDocument", true));
        using (var reader = XmlReader.Create(target)) doc.Load(reader);
        if (!(bool)xdt.GetMethod("Apply").Invoke(transformation, new object[] { doc })) throw new Exception(dir);
        doc.Save(result);
      } else {
        var doc = XDocument.Load(target, LoadOptions.PreserveWhitespace);
        if (File.Exists(dir + "/redirect.txt")) {
          // What BindingRedirectManager of Visual Studio does, which nuget.exe lacks.
          var to = File.ReadAllText(dir + "/redirect.txt").Split(' ');
          XNamespace ns = "urn:schemas-microsoft-com:asm.v1";
          var redirect = doc.Root.Element("runtime").Elements(ns + "assemblyBinding").Elements(ns + "dependentAssembly")
            .First(d => (string)d.Element(ns + "assemblyIdentity").Attribute("name") == to[0]).Element(ns + "bindingRedirect");
          redirect.SetAttributeValue("oldVersion", "0.0.0.0-" + to[1]);
          redirect.SetAttributeValue("newVersion", to[1]);
        } else if (File.Exists(dir + "/merge.xml")) {
          merge.Invoke(null, new object[] { doc.Root, Parse(dir + "/merge.xml"), actions });
        } else {
          var fragment = Parse(dir + "/except.xml");
          var kept = new XElement(fragment.Name);
          if (File.Exists(dir + "/other.xml")) merge.Invoke(null, new object[] { kept, Parse(dir + "/other.xml"), actions });
          except.Invoke(null, new object[] { doc.Root, except.Invoke(null, new object[] { fragment, kept }) });
        }
        doc.Save(result);
      }
      File.WriteAllBytes(dir + "/want.xml", result.ToArray());
    }
  }
}
