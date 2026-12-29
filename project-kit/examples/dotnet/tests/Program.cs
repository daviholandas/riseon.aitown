using System;
using FactoryExample;

Check("  Hello  World  ", "hello-world");
Check("   ", "");
Console.WriteLine("Slug assertions passed");

static void Check(string input, string expected)
{
    string actual = Slug.FromTitle(input);
    if (actual != expected)
    {
        throw new Exception($"Expected '{expected}', got '{actual}'");
    }
}
