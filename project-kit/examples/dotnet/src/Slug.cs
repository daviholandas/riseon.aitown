using System;

namespace FactoryExample;

public static class Slug
{
    public static string FromTitle(string title)
    {
        return string.Join("-", title.ToLowerInvariant().Split(' ', StringSplitOptions.RemoveEmptyEntries));
    }
}
