fn count_words(input: &str) -> usize {
    input.split_whitespace().count()
}

fn main() {
    let count: usize = std::env::args().skip(1).map(|arg| count_words(&arg)).sum();
    println!("{count}");
}

#[cfg(test)]
mod tests {
    use super::count_words;

    #[test]
    fn counts_words_across_whitespace() {
        assert_eq!(count_words("one\t two\nthree"), 3);
        assert_eq!(count_words("  "), 0);
    }
}
