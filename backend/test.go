package main

import (
	"fmt"
	"time"
)

func printNumbers(ch chan string) {
	for i := 1; i <= 5; i++ {
		fmt.Println(i)
		time.Sleep(time.Second)
	}
	ch <- "Printing Numbers Completed"
}

func main() {
	ch := make(chan string)
	go printNumbers(ch) // runs in the background
	fmt.Println("Hello from main")
	time.Sleep(time.Second)
	fmt.Println("Hello from main 2")
	msg := <-ch      // receive message
	fmt.Println(msg) // wait for goroutine to finish
	time.Sleep(6 * time.Second)
}
