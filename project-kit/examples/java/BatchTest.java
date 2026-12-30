import java.util.List;

final class BatchTest {
    public static void main(String[] args) {
        check(List.of("pending", "complete", "pending"), 2);
        check(List.of(), 0);
        System.out.println("Batch assertions passed");
    }

    private static void check(List<String> states, long expected) {
        long actual = Batch.countPending(states);
        if (actual != expected) {
            throw new AssertionError("Expected " + expected + ", got " + actual);
        }
    }
}
