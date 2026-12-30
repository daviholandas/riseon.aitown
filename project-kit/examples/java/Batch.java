import java.util.List;

final class Batch {
    static long countPending(List<String> states) {
        return states.stream().filter("pending"::equals).count();
    }
}
